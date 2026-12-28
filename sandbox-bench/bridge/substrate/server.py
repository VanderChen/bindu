"""Dedicated, single-run Unix bridge. Every Actor belongs to one create intent."""
import argparse
from concurrent.futures import ThreadPoolExecutor
from datetime import datetime, timezone
import hashlib
import json
import os
from pathlib import Path
import re
import secrets
import signal
import socketserver
import subprocess
import threading
import time

import grpc
import yaml
from kuasar_e2b.protocol import BridgeError, PROTOCOL_VERSION, failure, parse_deadline, success

from .guest import Guest, check, remaining
from .observer import KataStats, Observer, binding, run, verify


class Actor:
    def __init__(self, node, event, request):
        self.node, self.event, self.request = node, event, request
        self.lock = threading.Lock()
        self.name = "bench-" + secrets.token_hex(16)
        self.guest = Guest(node.space, self.name)
        self.uid = self.activation = None
        self.paused = self.verified = self.deleted = False
        self.uncertain = self.delivered = False
        self.attempts = set()

    def identity(self, actor):
        m = actor["metadata"]
        verify(m["name"] == self.name and m["atespace"] == self.node.space and
               actor["actorTemplate"] == self.node.ref and
               re.fullmatch("[0-9a-f-]{36}", m["uid"]) and
               (not self.uid or self.uid == m["uid"]), "Actor identity changed")
        return m["uid"]

    def action(self, end, verb, *args):
        obj = self.node.ate(end, verb, "actor", self.name, *args)
        uid = self.identity(obj)
        if verb == "create":
            self.uid = uid
        status = obj["status"]
        self.event(verb, uid=uid, name=self.name, state=status["state"],
                   assignment=status.get("workerAssignment"))
        return status

    def suspended(self, status, owner):
        verify(status["state"] == "ACTOR_STATE_SUSPENDED", "suspend not observed")
        snapshot = max(status["snapshots"], key=lambda x: int(x["generation"]))
        verify(snapshot["actorTemplateUid"] == self.node.b["template_uid"]
               and snapshot["owner"] == "SNAPSHOT_OWNER_" + owner
               and (owner != "TAG" or snapshot["uuid"] == self.node.golden)
               and snapshot["fidelity"] == "SNAPSHOT_FIDELITY_MEMORY"
               and snapshot["sandboxRuntime"] == self.node.runtime
               and snapshot["durableSnapshot"]["state"] == "SNAPSHOT_STORAGE_STATE_COMPLETED",
               "wrong or incomplete snapshot")
        self.event("snapshot", uid=self.uid, owner=owner, snapshot=snapshot["uuid"])
        self.paused, self.verified = True, False

    def handle(self):
        return dict(sandbox_id=self.uid, template_id=self.node.ref["name"], state="running",
                    execution_id=self.activation)

    def resume(self, end):
        check(self.paused, "explicit resume requires suspended Actor", "admission_denied")
        self.action(end, "resume")
        activation = self.node.activation(self.action(end, "get"))
        verify(activation != self.activation, "stale activation")
        self.activation = activation
        self.guest.connect(end)
        self.paused = False
        return self.handle()

    def info(self, end):
        first = not self.verified
        self.verified = False
        verify(self.node.activation(self.action(end, "get")) == self.activation, "activation changed")
        observed = None
        if first:
            limit = None
            if self.node.kata:
                observed = self.node.inspect(end, self.uid)
                limit = observed["payload"]["kata"]["limit"]
            proof = self.guest.verify(end, self.node.b, limit)
            self.event("guest", uid=self.uid, **proof)
        result = dict(**self.handle(), **(observed or self.node.inspect(end, self.uid)))
        self.event("placement", uid=self.uid, **result)
        self.verified = True
        return result

    def execute(self, end, params):
        key, argv = params.get("idempotency_key"), params["command"]
        is_workload = argv[:4] == ["sandbox-bench-agent", "agent", "workloads", "run"]
        if is_workload:
            check(self.verified and not self.uncertain and key and key not in self.attempts,
                  "unverified or duplicate workload request", "admission_denied")
            self.attempts.add(key)
        start = time.monotonic_ns()
        try:
            result = self.guest.execute(argv, end)
        except Exception:
            if is_workload:
                self.uncertain = True
            self.event("exec_error", uid=self.uid, workload=bool(is_workload),
                       task_id=key if is_workload else None, start_ns=start)
            raise
        self.event("exec", uid=self.uid, task_id=key if is_workload else None,
                   start_ns=start, execution_id=result["execution_id"],
                   exit_code=result["exit_code"], truncated=result["truncated"])
        return dict(sandbox_id=self.uid, **result)

    def present(self, end):
        listing = self.node.ate(end, "get", "actor")
        check(not listing.get("nextPageToken"), "partial Actor list", "cleanup_failed")
        found = [a for a in listing.get("actors", []) if a["metadata"]["name"] == self.name]
        if found:
            obj, = found
            check(self.uid and self.identity(obj) == self.uid, "unconfirmed Actor", "cleanup_failed")
        return bool(found)

    def delete(self, end):
        self.guest.close()
        if self.present(end):
            # v1.1.0 deletes by name. Require an exclusive atespace, a random
            # per-intent name and matching UID immediately before deletion.
            run(end, "kubectl-ate", "delete", "actor", self.name, "-a", self.node.space)
            while self.present(end):
                time.sleep(min(.15, remaining(end)))
        self.deleted = True
        self.event("absent", uid=self.uid, name=self.name)
        return dict(sandbox_id=self.uid, deleted=True)

    def audit_files(self, end):
        # Called only after the scoring barrier, on an explicit delete.
        # Never delay cleanup after a command with unknown terminal state.
        if not self.attempts or self.uncertain or not self.verified or self.paused:
            return
        paths = ["/tmp/sandbox-bench-agent/" + re.sub("[^a-zA-Z0-9_-]", "_", key) + f"/{part}/{part}.bin"
                 for key in sorted(self.attempts) for part in ("data", "persistence")]
        try:
            r = self.guest.execute(["stat", "-c", "%s %n", *paths], min(end, time.monotonic() + 5))
            check(not r["exit_code"] and not r["truncated"], "stat failed")
            sizes = {path: int(size) for size, path in (line.split() for line in r["stdout"].splitlines())}
            check(len(sizes) == len(paths) and sizes.keys() == set(paths), "missing files")
        except Exception:
            self.event("audit_failed", uid=self.uid)
        else:
            self.event("retained", uid=self.uid, files=sizes)


class Bridge:
    def __init__(self, provider, state, audit_mix=False, kata=None):
        self.audit_mix = audit_mix
        self.guard = threading.Lock()
        self.state = state
        self.keys, self.sessions = {}, {}
        self.binding = binding(provider)
        self.node = Observer(provider, time.monotonic() + 60, kata)
        self.event("version", **self.node.version)

    def event(self, op, **data):
        row = dict(utc=datetime.now(timezone.utc).isoformat(), monotonic_ns=time.monotonic_ns(),
                   op=op, **data)
        with self.guard, (self.state / "events.jsonl").open("a") as f:
            print(json.dumps(row, separators=(",", ":"), allow_nan=False), file=f)

    def create(self, end, params):
        req, key = params["request_id"], params["idempotency_key"]
        check(req and key, "missing create identity", "admission_denied")
        with self.guard:
            actor = self.keys.get(key)
            if not actor:
                actor = self.keys[key] = Actor(self.node, self.event, req)
                fresh = True
            else:
                fresh = False
        with actor.lock:
            remaining(end)
            if not fresh:
                check(actor.request == req and actor.delivered and not actor.deleted and not actor.paused,
                      "create intent cannot be replayed", "admission_denied")
                return actor.handle()
            self.event("intent", request_id=req, name=actor.name,
                       key_hash=hashlib.sha256(key.encode()).hexdigest())
            try:
                self.node.template(end)
                status = actor.action(end, "create", "--template", self.node.ref["name"])
                actor.suspended(status, "TAG")
                handle = actor.resume(end)
                remaining(end)
                with self.guard:
                    check(actor.uid not in self.sessions, "duplicate Actor UID")
                    self.sessions[actor.uid] = actor
                return dict(handle, new=True)
            except Exception:
                try:
                    self.event("failed_create", name=actor.name, uid=actor.uid)
                finally:
                    actor.delete(time.monotonic() + 60)
                raise

    def delivery(self, uid, delivered):
        with self.guard:
            actor = self.sessions[uid]
        with actor.lock:
            if delivered:
                actor.delivered = True
            elif not actor.delivered and not actor.deleted:
                try:
                    self.event("lost_create", name=actor.name, uid=actor.uid)
                finally:
                    actor.delete(time.monotonic() + 75)

    def dispatch(self, method, params):
        check(params["protocol_version"] == PROTOCOL_VERSION, "bridge version mismatch")
        end = time.monotonic() + parse_deadline(params["deadline"])
        if method == "version":
            return self.node.version
        check(params["placement_domain_id"] == self.binding and
              params["template_id"] == self.node.ref["name"], "stale binding", "template_binding_missing")
        if method == "create":
            return self.create(end, params)
        with self.guard:
            actor = self.sessions.get(params["sandbox_id"])
        check(actor, "unknown Actor", "placement_route_missing")
        with actor.lock:
            remaining(end)
            if method == "kill":
                if actor.deleted:
                    return dict(sandbox_id=actor.uid, deleted=True)
                try:
                    if self.audit_mix:
                        actor.audit_files(end)
                finally:
                    deleted = actor.delete(end)
                return deleted
            check(not actor.deleted, "deleted Actor", "placement_route_missing")
            if method == "connect_resume":
                return actor.resume(end)
            check(not actor.paused, "Actor needs explicit resume", "admission_denied")
            if method == "pause":
                actor.guest.close()
                actor.action(end, "suspend", "--mode", "sync")
                actor.suspended(actor.action(end, "get"), "ACTOR")
                return {}
            if method == "info":
                return actor.info(end)
            if method == "exec":
                return actor.execute(end, params)
            raise BridgeError("capability_unsupported", "unknown method")

    def close(self):
        def cleanup(actor):
            with actor.lock:
                if not actor.deleted or not actor.uid:
                    try:
                        actor.delete(time.monotonic() + 75)
                    except Exception:
                        self.event("unreconciled", name=actor.name, uid=actor.uid)
                        return False
                return True

        with ThreadPoolExecutor(max_workers=8) as pool:
            results = list(pool.map(cleanup, self.keys.values()))
        self.event("shutdown", intents=len(results), clean=all(results))
        check(all(results), "unreconciled Actor intents", "cleanup_failed")


class Handler(socketserver.StreamRequestHandler):
    def handle(self):
        self.connection.settimeout(10)
        rid, method = None, None
        try:
            req = json.loads(self.rfile.readline(2 << 20))
            rid, method = req["id"], req["method"]
            check(req["jsonrpc"] == "2.0" and rid and rid == req["params"]["request_id"], "invalid RPC")
            reply = success(rid, self.server.bridge.dispatch(method, req["params"]))
        except BridgeError as exc:
            reply = failure(rid, exc)
        except (grpc.FutureTimeoutError, subprocess.TimeoutExpired, TimeoutError):
            reply = failure(rid, BridgeError("timeout", "operation deadline exceeded"))
        except grpc.RpcError as exc:
            code = exc.code()
            category = "timeout" if code == grpc.StatusCode.DEADLINE_EXCEEDED else "platform_error"
            reply = failure(rid, BridgeError(category, "guest RPC " + code.name))
        except Exception as exc:
            reply = failure(rid, BridgeError("platform_error", type(exc).__name__))
        if "error" in reply:
            self.server.bridge.event("rpc_error", method=method, **reply["error"]["data"])
        created = reply.get("result", {}) if method == "create" else {}
        delivered = False
        try:
            self.wfile.write(json.dumps(reply, allow_nan=False).encode() + b"\n")
            delivered = True
        except (BrokenPipeError, ConnectionResetError, TimeoutError):
            self.server.bridge.event("client_gone", method=method)
        finally:
            if created.get("new"):
                self.server.bridge.delivery(created["sandbox_id"], delivered)


class Server(socketserver.ThreadingUnixStreamServer):
    request_queue_size = 64
    daemon_threads = False


def select_provider(p):
    providers = p["providers"]
    name = p.get("default_provider")
    if not name:
        if "kuasar" in providers:
            name = "kuasar"
        elif len(providers) == 1:
            name = next(iter(providers))
    check(name in providers, "missing default provider")
    provider = providers[name]
    check(provider["enabled"] and provider["type"] == "substrate", "inactive provider")
    return provider


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--experiment", type=Path, required=True)
    parser.add_argument("--state", type=Path, required=True)
    parser.add_argument("--kata-stats", type=Path, help="trusted local Kata StatsContainer observer")
    parser.add_argument("--kata-stats-sha256", help="pinned SHA-256 of --kata-stats")
    parser.add_argument("--audit-mix-files", action="store_true",
                        help="record WL-MIX file sizes just before deletion")
    args = parser.parse_args()
    os.umask(0o077)
    p = yaml.safe_load(args.experiment.read_text())["sandbox_platform"]
    provider = select_provider(p)
    path = Path(provider["substrate"]["bridge_uds"])
    parent = path.parent.stat()
    check(path.is_absolute() and parent.st_uid == os.geteuid() and not parent.st_mode & 0o077,
          "use an owner-only socket directory")
    args.state.mkdir(mode=0o700)
    kata = None
    if args.kata_stats is not None or args.kata_stats_sha256 is not None:
        kata = KataStats(args.kata_stats, args.kata_stats_sha256)
    bridge = Bridge(provider, args.state, args.audit_mix_files, kata)
    with Server(str(path), Handler) as server:
        server.bridge = bridge
        os.chmod(path, 0o600)
        def stop(*_):
            threading.Thread(target=server.shutdown).start()
        signal.signal(signal.SIGTERM, stop)
        signal.signal(signal.SIGINT, stop)
        try:
            server.serve_forever(poll_interval=.1)
        finally:
            path.unlink(missing_ok=True)
    bridge.close()


if __name__ == "__main__":
    main()
