"""Tests with the same generated guest.proto classes used by the live bridge."""
from datetime import datetime, timedelta, timezone
import hashlib
import json
from types import SimpleNamespace
import threading
import time
from unittest.mock import Mock

import pytest
import yaml
import guest_pb2 as rpc
from kuasar_e2b.protocol import BridgeError
from . import server
from .guest import BINARY, Guest, LIMIT, collect, limit_paths
from .observer import KataStats, Observer, binding


def terminal(pid="p", state=rpc.PROCESS_STATE_EXITED):
    return rpc.ProcessOutput(exit=rpc.Process(process_id=pid, state=state, exit_code=23))


@pytest.mark.parametrize("messages", [
    [], [rpc.ProcessOutput()], [terminal("another")], [terminal(state=rpc.PROCESS_STATE_RUNNING)],
    [terminal(), terminal()], [terminal(), rpc.ProcessOutput(stdout=b"late")],
])
def test_invalid_stream(messages):
    with pytest.raises(BridgeError):
        collect(messages, "p")


def test_stream_and_target():
    g = Guest("space", "actor")
    g.proc = Mock()
    g.proc.poll.return_value = None
    g.stub = Mock()
    g.stub.StartProcess.return_value = rpc.Process(process_id="p", command=[BINARY, "a b"])
    stream = Mock()
    stream.__iter__ = Mock(return_value=iter([rpc.ProcessOutput(stdout=b"a" * (LIMIT + 8)),
                                               rpc.ProcessOutput(stderr=b"err"), terminal()]))
    g.stub.StreamProcessOutput.return_value = stream
    result = g.execute(["sandbox-bench-agent", "a b"], time.monotonic() + 5)
    assert result["exit_code"] == 23 and result["stdout"] == "a" * LIMIT
    assert result["truncated"] and result["stderr"] == "err"
    for method in [g.stub.StartProcess, g.stub.StreamProcessOutput]:
        assert method.call_count == 1
        assert method.call_args.kwargs["metadata"] == (("ate-target-actor", "space/actor"),)
        assert 0 < method.call_args.kwargs["timeout"] <= 5
    assert g.stub.StreamProcessOutput.call_args.args[0].follow
    assert g.stub.StartProcess.call_args.args[0].timeout.ToNanoseconds() > 0
    with pytest.raises(BridgeError):
        g.execute(["mismatch"], time.monotonic() + 5)
    with pytest.raises(BridgeError, match="deadline"):
        g.execute(["true"], time.monotonic() - 1)
    assert g.stub.StartProcess.call_count == 2


def test_guest_controller():
    mounts = ["1 0 0:42 /parent /sys/fs/cgroup rw - cgroup2 cgroup rw"]
    assert list(limit_paths(["0::/parent/child"], mounts)) == [
        "/sys/fs/cgroup/child/memory.max", "/sys/fs/cgroup/memory.max"]
    assert list(limit_paths(["0::/other"], mounts)) == []
    with pytest.raises(BridgeError):
        list(limit_paths(["0::/../child"], mounts))


@pytest.mark.parametrize("mounted,limit,kata,group,ok", [
    (False, None, None, "0::/", False), (False, None, 1024, "0::/", False),
    (False, None, 1536, "0::/", True), (False, None, 1536, "0::/other", False),
    (False, None, 1536, "1:cpu:/", False),
    (True, 1536, 1536, "0::/", True), (True, 1536, None, "0::/", True),
    (True, 1024, 1536, "0::/", False), (True, 1536, 1024, "0::/", False),
    (True, None, 1536, "0::/", False),
])
def test_explicit_cap(mounted, limit, kata, group, ok):
    guest = Guest("s", "a")
    mount = "1 0 0:1 / /tmp rw - virtiofs work rw"
    if mounted:
        mount += "\n2 0 0:2 / /sys/fs/cgroup rw - cgroup2 cgroup rw"
    limits = "" if limit is None else f"/sys/fs/cgroup/memory.max {limit << 20}"
    guest.execute = Mock(side_effect=[dict(exit_code=0, truncated=False, stdout=x) for x in
                         ("digest agent", mount, "4096 900000", "0-1", group, limits, "6")])
    b = dict(cpu_milli=2000, agent_sha256="digest", container_mib=1536)
    if ok:
        assert guest.verify(5, b, kata and kata << 20)["groups"] == ["0::/"]
    else:
        with pytest.raises(BridgeError, match="memory limit mismatch"):
            guest.verify(5, b, kata and kata << 20)


def test_kata_proof(tmp_path, provider):
    path = tmp_path / "stats"
    for file, digest in [(None, "a"*64), (path, "bad"), (path, None), (server.Path("p"), "a"*64)]:
        with pytest.raises(BridgeError):
            KataStats(file, digest)
    end = time.monotonic() + 10
    cap = 1536 << 20
    valid = dict(actor_uid="uid", pid="42", container="c_guest", current=17, limit=cap,
                 peak=20, failcnt=0)

    def helper(**overrides):
        result = json.dumps(dict(valid, **overrides))
        path.write_text("#!/bin/sh\n[ \"$1:$2\" = '42:uid' ] || exit 1\necho '" + result + "'\n")
        path.chmod(0o700)
        return KataStats(path, hashlib.sha256(path.read_bytes()).hexdigest())

    observer = helper()
    assert observer.read(end, "uid", 42, cap) == valid
    with pytest.raises(BridgeError, match="explicit container limit"):
        Observer(provider, end, observer)
    path.chmod(0o720)
    with pytest.raises(BridgeError, match="untrusted"):
        observer.read(end, "uid", 42, cap)
    for field, value in [("actor_uid", "other"), ("pid", "43"), ("container", "c_other"),
                         ("limit", cap + 1), ("current", 0)]:
        with pytest.raises(BridgeError, match="wrong Kata"):
            helper(**{field: value}).read(end, "uid", 42, cap)
    with pytest.raises(BridgeError, match="untrusted"):
        observer.read(end, "uid", 42, cap)


@pytest.fixture
def provider():
    path = server.Path(__file__).resolve().parents[2] / "examples/substrate.yaml"
    return yaml.safe_load(path.read_text())["sandbox_platform"]["providers"]["actors"]


def test_binding_and_assignment(provider):
    original = binding(provider)
    b = provider["substrate"]
    for key, value in list(b.items()):
        if key != "bridge_uds":
            b[key] = str(value) + "!"
            assert binding(provider) != original
            b[key] = value
    observer = Observer.__new__(Observer)
    observer.b, observer.pod = b, {"workerPodUid": b["worker_pod_uid"]}
    observer.runtime, observer.epoch = {"sandboxClass": "microvm"}, "1"
    a = dict(observer.pod, actorActivationUid="active", workerEpoch="1", sandboxRuntime=observer.runtime)
    status = dict(state="ACTOR_STATE_RUNNING", assignedNode=b["node_id"], workerAssignment=a)
    assert observer.activation(status) == "active"
    for k in a:
        with pytest.raises(BridgeError):
            observer.activation(dict(status, workerAssignment=dict(a, **{k: ""})))


def actor_obj(actor, uid):
    return dict(metadata=dict(name=actor.name, atespace=actor.node.space, uid=uid),
                actorTemplate=actor.node.ref)


def test_ownership_and_delete(monkeypatch):
    node = SimpleNamespace(space="bench", ref={"name": "test"}, ate=Mock())
    actor = server.Actor(node, Mock(), "req")
    end = time.monotonic() + 30
    delete = Mock()
    monkeypatch.setattr(server, "run", delete)
    uid = "11111111-1111-1111-1111-111111111111"
    node.ate.return_value = {"actors": [actor_obj(actor, uid)]}
    for expected in [None, uid.replace("1", "2")]:
        actor.uid = expected
        with pytest.raises(BridgeError):
            actor.delete(end)
        delete.assert_not_called()
    actor.uid = uid
    node.ate.side_effect = [node.ate.return_value, {}, {}]
    assert actor.delete(end)["deleted"]
    assert actor.delete(end)["deleted"]
    delete.assert_called_once()
    node.ate.side_effect = [dict(nextPageToken="more")]
    with pytest.raises(BridgeError):
        actor.delete(end)


def test_snapshot_validation():
    node = SimpleNamespace(space="bench", b={"template_uid": "template"}, runtime={"test": True}, golden="id")
    actor = server.Actor(node, Mock(), "req")
    snapshot = dict(owner="SNAPSHOT_OWNER_TAG", actorTemplateUid="template",
                    fidelity="SNAPSHOT_FIDELITY_MEMORY", sandboxRuntime=node.runtime,
                    durableSnapshot=dict(state="SNAPSHOT_STORAGE_STATE_COMPLETED"), generation=1, uuid="id")
    status = dict(state="ACTOR_STATE_SUSPENDED", snapshots=[snapshot])
    actor.suspended(status, "TAG")
    assert actor.paused
    for field in ["owner", "actorTemplateUid", "fidelity", "sandboxRuntime", "uuid"]:
        with pytest.raises(BridgeError):
            actor.suspended(dict(status, snapshots=[snapshot, dict(snapshot, generation=2, **{field: "x"})]), "TAG")


def test_no_replay_and_binding(provider, tmp_path, monkeypatch):
    node = Mock()
    node.ref, node.version = {"name": "mix"}, {}
    monkeypatch.setattr(server, "Observer", lambda *_: node)
    bridge = server.Bridge(provider, tmp_path)
    params = dict(request_id="r", idempotency_key="k", placement_domain_id=binding(provider),
                  template_id="mix", protocol_version=server.PROTOCOL_VERSION,
                  deadline=(datetime.now(timezone.utc) + timedelta(seconds=30)).isoformat())
    with pytest.raises(BridgeError):
        bridge.dispatch("create", dict(params, template_id="bad"))
    assert not bridge.keys
    node.ate.side_effect = [TimeoutError(), {}, {}]
    with pytest.raises(TimeoutError):
        bridge.dispatch("create", params)
    with pytest.raises(BridgeError):
        bridge.dispatch("create", params)
    assert node.ate.call_count == 2
    bridge.close()
    assert node.ate.call_count == 3


def test_uncertain_workload_is_not_retried():
    actor = server.Actor(SimpleNamespace(space="bench"), Mock(), "req")
    actor.verified = True
    actor.guest.execute = Mock(side_effect=TimeoutError())
    params = dict(idempotency_key="task", command=["sandbox-bench-agent", "agent", "workloads", "run"])
    with pytest.raises(TimeoutError):
        actor.execute(1, params)
    with pytest.raises(BridgeError):
        actor.execute(2, params)
    with pytest.raises(BridgeError):
        actor.execute(3, dict(params, idempotency_key="other"))
    actor.audit_files(4)
    actor.guest.execute.assert_called_once()


def test_alias(provider):
    assert server.select_provider(dict(providers={"only": provider})) is provider
    with pytest.raises(BridgeError):
        server.select_provider(dict(providers={"one": provider, "two": provider}))


def test_no_execution_after_placement_loss():
    node = Mock()
    node.ref = {"name": "mix"}
    node.activation.return_value = "a"
    node.inspect.side_effect = BridgeError("placement_verification_failed", "KVM missing")
    actor = server.Actor(node, Mock(), "r")
    actor.activation, actor.verified = "a", True
    actor.action = Mock(return_value={})
    actor.guest = Mock()
    with pytest.raises(BridgeError):
        actor.info(1)
    with pytest.raises(BridgeError):
        actor.execute(2, dict(command=["sandbox-bench-agent", "agent", "workloads", "run"], idempotency_key="t"))
    actor.guest.execute.assert_not_called()


def test_lost_create_and_shutdown_join_the_actor_lock(provider, tmp_path, monkeypatch):
    node = SimpleNamespace(space="bench", version={}, ate=Mock(return_value={}))
    monkeypatch.setattr(server, "Observer", lambda *_: node)
    bridge = server.Bridge(provider, tmp_path)
    actor = server.Actor(node, bridge.event, "r")
    actor.uid = "u"
    bridge.keys["key"] = bridge.sessions["u"] = actor
    with actor.lock:
        lost = threading.Thread(target=bridge.delivery, args=("u", False))
        close = threading.Thread(target=bridge.close)
        lost.start()
        close.start()
        node.ate.assert_not_called()
    lost.join(5)
    close.join(5)
    assert not lost.is_alive() and not close.is_alive() and actor.deleted
    node.ate.assert_called_once()


def test_retention_after_work_only():
    event = Mock()
    actor = server.Actor(SimpleNamespace(space="bench"), event, "r")
    actor.attempts.add("task")
    actor.verified = True
    actor.guest.execute = Mock(return_value=dict(exit_code=0, truncated=False, stdout=(
        "134217728 /tmp/sandbox-bench-agent/task/data/data.bin\n"
        "33554432 /tmp/sandbox-bench-agent/task/persistence/persistence.bin\n")))
    actor.audit_files(time.monotonic() + 10)
    assert event.call_args.args == ("retained",)
    assert sum(event.call_args.kwargs["files"].values()) == 160 << 20


def test_evidence_io_failure_cannot_prevent_cleanup(provider, tmp_path, monkeypatch):
    node = SimpleNamespace(space="bench", ref={"name": "mix"}, version={})
    monkeypatch.setattr(server, "Observer", lambda *_: node)
    bridge = server.Bridge(provider, tmp_path, audit_mix=True)
    actor = server.Actor(node, bridge.event, "req")
    bridge.sessions["u"] = actor
    actor.audit_files = Mock(side_effect=OSError())
    actor.delete = Mock()
    with pytest.raises(OSError):
        bridge.dispatch("kill", dict(protocol_version=server.PROTOCOL_VERSION, sandbox_id="u",
                        placement_domain_id=bridge.binding, template_id="mix",
                        deadline=(datetime.now(timezone.utc) + timedelta(seconds=30)).isoformat()))
    actor.delete.assert_called_once()
    bridge.event = Mock(side_effect=OSError())
    with pytest.raises(OSError):
        bridge.delivery("u", False)
    assert actor.delete.call_count == 2
    bridge.event = Mock(side_effect=[None, OSError()])
    node.template = Mock(side_effect=TimeoutError())
    delete = Mock()
    monkeypatch.setattr(server.Actor, "delete", delete)
    with pytest.raises(OSError):
        bridge.create(time.monotonic() + 30, dict(request_id="req", idempotency_key="fresh"))
    assert bridge.event.call_args.args[0] == "failed_create"
    delete.assert_called_once()


def test_observer_rechecks_cap_and_revokes_execution():
    node = Mock()
    node.ref, node.b = {"name": "capped"}, dict(container_mib=1536)
    node.activation.return_value = "active"
    cap = 1536 << 20
    node.inspect.side_effect = [dict(payload=dict(kata=dict(limit=cap))),
                                BridgeError("placement_verification_failed", "drift")]
    actor = server.Actor(node, Mock(), "r")
    actor.uid, actor.activation = "uid", "active"
    actor.action = Mock(return_value={})
    actor.guest.verify = Mock(return_value={})
    actor.info(10)
    actor.guest.verify.assert_called_once_with(10, node.b, cap)
    assert actor.verified
    with pytest.raises(BridgeError, match="drift"):
        actor.info(20)
    assert not actor.verified and node.inspect.call_count == 2
