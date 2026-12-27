"""Read-only, host-local proof for the Cubelet Linux/XFS deployment."""

import hashlib
import os
import re
import socket
from pathlib import Path

from kuasar_e2b.protocol import BridgeError


def node_id():
    machine = hashlib.sha256(Path("/etc/machine-id").read_bytes()).hexdigest()
    return socket.gethostname() + "-" + machine[:12]


def local_vmm(sandbox_id, vcpus, proc=Path("/proc"), cgroups=Path("/sys/fs/cgroup"),
              kvm=Path("/sys/kernel/debug/kvm")):
    """Match the exact ID in argv, the Cube shim executable and live KVM fds.

    KVM debugfs names the thread which opened the VM fd. In the threaded
    Cube shim this TID differs from the TGID listed in cgroup.procs. Link
    the two through /proc, keeping the group leader as the process ID.
    """
    matches = []
    for vm in kvm.glob("[0-9]*-*"):
        match = re.fullmatch(r"(\d+)-(\d+)", vm.name)
        if not match or not vm.is_dir():
            continue
        tid, vmfd = match.groups()
        path = proc / tid
        try:
            if (path / "comm").read_text().strip() != "vmm":
                continue
            if (path / "exe").resolve().name != "containerd-shim-cube-rs":
                continue
            if sandbox_id.encode() not in (path / "cmdline").read_bytes().split(b"\0"):
                continue
            cg = (path / "cgroup").read_text().strip().removeprefix("0::")
            if not re.fullmatch(r"/cube_sandbox(_v2)?/sandbox/\d+", cg):
                continue
            leader = re.search(r"^Tgid:\s*(\d+)$", (path / "status").read_text(), re.M)
            if not leader:
                continue
            pid = leader[1]
            if pid not in (cgroups / cg[1:] / "cgroup.procs").read_text().split():
                continue
            tasks = proc / pid / "task"
            if not (tasks / tid).is_dir() or os.readlink(path / "fd" / vmfd) != "anon_inode:kvm-vm":
                continue
            fds = set()
            for fd in (path / "fd").iterdir():
                try:
                    fds.add(os.readlink(fd))
                except FileNotFoundError:
                    continue
            if not {"/dev/kvm", "anon_inode:kvm-vm"} <= fds:
                continue
            if {f for f in fds if f.startswith("anon_inode:kvm-vcpu:")} != {
                f"anon_inode:kvm-vcpu:{idx}" for idx in range(vcpus)
            }:
                continue
            matches.append({
                "pid": [int(pid)],
                "tids": sorted(int(t.name) for t in tasks.iterdir()),
                "cgroup_path": cg, "node_id": node_id(), "observer_trusted": True,
            })
        except (FileNotFoundError, ProcessLookupError):
            continue
    if len(matches) != 1:
        raise BridgeError("placement_verification_failed", f"found {len(matches)} matching Cube VMMs")
    return matches[0]
