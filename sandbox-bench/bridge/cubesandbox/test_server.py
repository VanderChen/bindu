import os
import shlex
from types import SimpleNamespace

import pytest

import observer
from server import BridgeError, OUTPUT_LIMIT, run


def test_exact_argv_and_output_bounds():
    argv = ["printf", "%s", "a 'quoted' value\n$(a)", "", ";"]
    def execute(command, **kwargs):
        assert shlex.split(command) == argv
        assert kwargs == {"request_timeout": 5, "timeout": 5}
        return SimpleNamespace(exit_code=12, stdout="x" * (OUTPUT_LIMIT + 1), stderr="failure")
    box = SimpleNamespace(commands=SimpleNamespace(run=execute), sandbox_id="b")
    result = run(box, argv, 5)
    assert result["exit_code"] == 12 and result["truncated"]
    assert len(result["stdout"]) == OUTPUT_LIMIT and result["stderr"] == "failure"
    for bad in [None, "sh -c", [], ["echo", "\0"]]:
        with pytest.raises(BridgeError):
            run(box, bad, 5)


def test_placement_requires_matching_cgroup_and_kvm(tmp_path):
    proc, cg = tmp_path / "proc", tmp_path / "cg"
    kvm = tmp_path / "kvm"
    (kvm / "346-1").mkdir(parents=True)
    path = proc / "346"
    (path / "fd").mkdir(parents=True)
    (proc / "345" / "task" / "346").mkdir(parents=True)
    (path / "status").write_text("Tgid:\t345\nPid:\t346\n")
    (path / "exe").symlink_to("/bin/containerd-shim-cube-rs")
    (path / "comm").write_text("vmm\n")
    (path / "cmdline").write_bytes(b"shim\0sid123\0")
    (path / "cgroup").write_text("0::/cube_sandbox/sandbox/4\n")
    group = cg / "cube_sandbox/sandbox/4"
    group.mkdir(parents=True)
    (group / "cgroup.procs").write_text("345\n")
    for i, fd in enumerate(["/dev/kvm", "anon_inode:kvm-vm", "anon_inode:kvm-vcpu:0"]):
        os.symlink(fd, path / "fd" / str(i))
    assert observer.local_vmm("sid123", 1, proc, cg, kvm)["pid"] == [345]
    for sid, count in [("sid", 1), ("sid123", 2)]:
        with pytest.raises(BridgeError):
            observer.local_vmm(sid, count, proc, cg, kvm)
    (kvm / "346-1").rename(kvm / "346-0")
    with pytest.raises(BridgeError):
        observer.local_vmm("sid123", 1, proc, cg, kvm)
    (kvm / "346-0").rename(kvm / "346-1")
    (group / "cgroup.procs").write_text("346\n")
    with pytest.raises(BridgeError):
        observer.local_vmm("sid123", 1, proc, cg, kvm)
