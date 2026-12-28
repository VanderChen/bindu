"""One foreground process per RPC, transported through the official mTLS proxy."""
import os
from pathlib import PurePosixPath
import re
import signal
import subprocess
import tempfile
import time

import grpc
from google.protobuf.duration_pb2 import Duration
import guest_pb2 as rpc
from guest_pb2_grpc import ProcessServiceStub
from kuasar_e2b.protocol import BridgeError

LIMIT = 256 << 10
BINARY = "/usr/local/bin/sandbox-bench-agent"


def remaining(end):
    seconds = end - time.monotonic()
    if seconds <= 0:
        raise BridgeError("timeout", "request deadline exceeded")
    return seconds


def check(ok, message, category="platform_error"):
    if not ok:
        raise BridgeError(category, message)


def collect(stream, pid):
    buffers = {"stdout": bytearray(), "stderr": bytearray()}
    exit_code, truncated = None, False
    for msg in stream:
        kind = msg.WhichOneof("output")
        check(exit_code is None and kind, "invalid or post-exit process output")
        if kind == "exit":
            check(msg.exit.process_id == pid and msg.exit.state == rpc.PROCESS_STATE_EXITED,
                  "process identity or terminal state mismatch")
            exit_code = msg.exit.exit_code
        else:
            check(kind in buffers, "unknown process output")
            chunk = getattr(msg, kind)
            space = LIMIT - len(buffers[kind])
            buffers[kind].extend(chunk[:space])
            truncated |= len(chunk) > space
    check(exit_code is not None, "missing exit event")
    return dict(execution_id=pid, exit_code=exit_code, truncated=truncated,
                **{k: v.decode(errors="replace") for k, v in buffers.items()})


def limit_paths(groups, mounts):
    """Resolve the memory controller from inside the guest's mount namespace."""
    for row in groups:
        ident, controllers, relative = row.split(":", 2)
        unified = (ident, controllers) == ("0", "")
        if not unified and "memory" not in controllers.split(","):
            continue
        member = PurePosixPath(relative)
        check(member.is_absolute() and ".." not in member.parts, "invalid cgroup path")
        for entry in mounts:
            head, tail = entry.split(" - ", 1)
            kind, _, opts = tail.split()[:3]
            if not (unified and kind == "cgroup2" or
                    not unified and kind == "cgroup" and "memory" in opts.split(",")):
                continue
            root, mount = (PurePosixPath(p) for p in head.split()[3:5])
            if not member.is_relative_to(root):
                continue
            directory = mount / member.relative_to(root)
            while True:
                yield str(directory / ("memory.max" if unified else "memory.limit_in_bytes"))
                if directory == mount:
                    break
                directory = directory.parent


class Guest:
    def __init__(self, space, name):
        self.name, self.space = name, space
        self.md = (("ate-target-actor", f"{space}/{name}"),)
        self.proc = self.channel = None

    def connect(self, end):
        end = min(end, time.monotonic() + 30)
        check(self.proc is None, "duplicate proxy")
        with tempfile.TemporaryFile() as out:
            self.proc = subprocess.Popen(
                ["kubectl-ate", "proxy", "actor", self.name, "0:80", "-a", self.space,
                 "--address", "127.0.0.1"], stdin=subprocess.DEVNULL, stdout=out, stderr=out)
            target = re.escape(f"{self.space}/{self.name}:80".encode())
            while True:
                self.live()
                found = re.search(rb"(?m)^Proxying (127\.0\.0\.1:\d+) -> " + target + rb"$",
                                  os.pread(out.fileno(), 8192, 0))
                if found:
                    break
                time.sleep(min(remaining(end), .05))
        self.channel = grpc.insecure_channel(found[1].decode(), options=(
            ("grpc.enable_retries", 0), ("grpc.enable_http_proxy", 0)))
        grpc.channel_ready_future(self.channel).result(timeout=remaining(end))
        self.stub = ProcessServiceStub(self.channel)

    def live(self):
        check(self.proc and self.proc.poll() is None, "router proxy exited", "placement_route_missing")

    def close(self):
        if self.channel:
            self.channel.close()
            self.channel = None
        if self.proc:
            if self.proc.poll() is None:
                self.proc.send_signal(signal.SIGINT)
                try:
                    self.proc.wait(timeout=5)
                except subprocess.TimeoutExpired:
                    self.proc.kill()
                    self.proc.wait(timeout=5)
            self.proc = None

    def execute(self, argv, end):
        start = time.monotonic()
        self.live()
        check(isinstance(argv, list) and argv and argv[0] and
              all(isinstance(x, str) and "\0" not in x for x in argv), "invalid argv")
        if argv[0] == "sandbox-bench-agent":
            argv = [BINARY, *argv[1:]]
        duration = Duration()
        duration.FromNanoseconds(max(1, int(1e9 * remaining(end))))
        proc = self.stub.StartProcess(rpc.StartProcessRequest(command=argv, timeout=duration),
                                      timeout=remaining(end), metadata=self.md)
        check(proc.process_id and list(proc.command) == argv, "unmatched process start")
        stream = self.stub.StreamProcessOutput(
            rpc.StreamProcessOutputRequest(process_id=proc.process_id, follow=True),
            timeout=remaining(end), metadata=self.md)
        try:
            result = collect(stream, proc.process_id)
        finally:
            stream.cancel()
        remaining(end)
        self.live()
        return dict(result, duration_ms=(time.monotonic() - start) * 1000)

    def verify(self, end, binding, kata_limit=None):
        def read(*args):
            result = self.execute(list(args), end)
            check(not result["exit_code"] and not result["truncated"], "guest verification failed")
            return result["stdout"].strip()

        digest = read("sha256sum", BINARY).split()[0]
        check(digest == binding["agent_sha256"], "guest agent digest mismatch", "template_binding_missing")
        mounts = read("cat", "/proc/self/mountinfo").splitlines()
        work, = [line for line in mounts if line.split()[4] == "/tmp"]
        check(work.split(" - ")[1].split()[0] == "virtiofs", "expected a durable /tmp mount")
        block, free = read("stat", "-fc", "%S %a", "/tmp").split()
        cpus = read("cat", "/sys/devices/system/cpu/online")
        count = binding["cpu_milli"] // 1000
        check(cpus == ("0" if count == 1 else f"0-{count - 1}"), "guest CPU mismatch")
        groups = read("cat", "/proc/self/cgroup").splitlines()
        controllers = [m for m in mounts if " - cgroup" in m]
        paths = list(limit_paths(groups, controllers))
        script = 'for f do if [ -r "$f" ]; then echo "$f $(cat "$f")"; fi; done'
        limits = dict(line.split() for line in read("sh", "-ec", script, "--", *paths).splitlines())
        cap = binding.get("container_mib", 0) << 20
        if cap:
            # A visible controller must always agree, including ancestor
            # limits. The root of a unified hierarchy may lack memory.max.
            visible = (paths and paths[0] in limits and set(paths[:-1]) <= limits.keys()
                       and min((int(v) for v in limits.values() if v != "max"), default=0) == cap)
            hidden = groups == ["0::/"] and not limits and kata_limit == cap
            check((kata_limit is None or kata_limit == cap) and (visible if controllers else hidden),
                  "guest memory limit mismatch", "template_binding_missing")
        return dict(agent_sha256=digest, guest_kernel=read("uname", "-r"), cpus=cpus,
                    mount=work, available_bytes=int(block) * int(free),
                    groups=groups, controllers=controllers, limits=limits)
