"""Verify Control metadata against a local Linux cgroup v2 and KVM host."""
import hashlib
import json
import os
from pathlib import Path
import re
import stat
import subprocess

from .guest import check, remaining


def run(end, *args):
    # CLI diagnostics and kubeconfig details must not cross the socket.
    p = subprocess.run(args, timeout=min(270, remaining(end)), stdin=subprocess.DEVNULL,
                       stdout=subprocess.PIPE, stderr=subprocess.DEVNULL)
    check(p.returncode == 0, f"{args[0]} {args[1]} exited {p.returncode}")
    return p.stdout


def verify(ok, reason):
    check(ok, reason, "placement_verification_failed")


class KataStats:
    """Optional host-side observer for guests whose cgroupfs is hidden."""
    def __init__(self, path, digest):
        verify(path and path.is_absolute() and digest and re.fullmatch("[a-f0-9]{64}", digest),
               "need an absolute Kata stats executable and its SHA-256")
        self.path, self.digest = path, digest

    def read(self, end, uid, pid, cap):
        # Execute the same file descriptor we hashed. The host operator
        # supplies both arguments at bridge startup, never via RPC or YAML.
        with self.path.open("rb") as f:
            fd = f.fileno()
            st = os.fstat(fd)
            verify(stat.S_ISREG(st.st_mode) and st.st_uid in (0, os.geteuid())
                   and not st.st_mode & 0o022 and st.st_mode & 0o100 and
                   hashlib.file_digest(f, "sha256").hexdigest() == self.digest,
                   "untrusted Kata stats executable")
            p = subprocess.run([f"/proc/self/fd/{fd}", str(pid), uid], pass_fds=(fd,),
                               timeout=min(6, remaining(end)), stdin=subprocess.DEVNULL,
                               stdout=subprocess.PIPE, stderr=subprocess.DEVNULL)
        verify(p.returncode == 0, "Kata container stats failed")
        s = json.loads(p.stdout)
        verify(s["actor_uid"] == uid and s["pid"] == str(pid) and s["container"] == "c_guest"
               and all(type(s[k]) is int and s[k] >= 0 for k in ("current", "limit", "peak", "failcnt"))
               and s["current"] > 0 and (not cap or s["limit"] == cap), "wrong Kata container or limit")
        return {k: s[k] for k in ("actor_uid", "pid", "container", "current", "limit", "peak", "failcnt")}


def binding(provider):
    b = provider["substrate"]
    keys = ("atespace", "worker_pool", "worker_pod_uid", "node_id", "template_id", "template_uid",
            "cpu_milli", "memory_mib", "container_mib", "agent_sha256", "guest_image",
            "worker_image", "vmm_sha256")
    fields = [provider["aggregate_release"], *(str(b.get(k, 0)) for k in keys)]
    return hashlib.sha256("\0".join(fields).encode()).hexdigest()


class Observer:
    def __init__(self, provider, end, kata=None):
        b = self.b = provider["substrate"]
        self.kata = kata
        verify(kata is None or b.get("container_mib", 0) > 0,
               "Kata observer requires an explicit container limit")
        self.space = b["atespace"]
        self.ref = dict(name=b["template_id"], atespace=self.space)
        self.pod, self.container = self.worker(end)
        release = provider["aggregate_release"]
        pool = self.kube(end, "workerpool", b["worker_pool"])["spec"]
        image, digest = b["worker_image"].split("@")
        verify(pool["workerImage"] == f"{image}:{release}@{digest}", "WorkerPool release mismatch")
        workers = json.loads(run(end, "kubectl-ate", "get", "worker", "-o", "json"))
        worker, = [w for w in workers["workers"] if w["workerPodUid"] == b["worker_pod_uid"]]
        st = worker["status"]
        verify(st["state"] == "WORKER_STATE_ACTIVE" and
               all(worker[k] == v for k, v in self.pod.items()) and
               st["registeredEpoch"] == st["observedEpoch"] == st["issuedEpoch"], "inactive Worker")
        self.epoch = st["registeredEpoch"]
        vm, = [c for c in st["sandboxClasses"] if c["sandboxClass"] == "microvm"]
        self.runtime = dict(sandboxClass="microvm", version=vm["defaultRuntime"]["version"])
        overhead = vm["defaultRuntime"]["actorOverhead"]
        self.memory_high = ((b["memory_mib"] << 20) + int(overhead["memoryBytes"]) +
                            int(overhead["memoryBytesPerGib"]) * b["memory_mib"] // 1024)
        self.template(end)
        tags = self.ate(end, "get", "tag")
        tag, = [t for t in tags["tags"] if t["metadata"]["name"] == b["template_uid"]]
        self.golden = tag["status"]["snapshot"]["uuid"]
        verify(self.golden and tag["status"]["actorTemplateUid"] == b["template_uid"]
               and tag["metadata"]["atespace"] == self.space and
               tag["status"]["snapshot"]["fidelity"] == "SNAPSHOT_FIDELITY_MEMORY",
               "wrong golden snapshot")
        self.version = dict(release=release, version=release, sdk_version="", components=dict(
            guest_protocol="ateenv.v1alpha", binding_sha256=binding(provider),
            worker_pod_uid=b["worker_pod_uid"], worker_image=b["worker_image"],
            guest_image=b["guest_image"], vmm_sha256=b["vmm_sha256"], golden_snapshot=self.golden))
        if self.kata:
            self.version["components"]["kata_stats_sha256"] = self.kata.digest

    def kube(self, end, *args):
        return json.loads(run(end, "kubectl", "-n", self.space, "get", *args, "-o", "json"))

    def ate(self, end, *args):
        return json.loads(run(end, "kubectl-ate", *args, "-a", self.space, "-o", "json"))

    def worker(self, end):
        b = self.b
        pod, = self.kube(end, "pod", "-l", "ate.dev/worker-pool=" + b["worker_pool"])["items"]
        status, = pod["status"]["containerStatuses"]
        container = status["containerID"].split("://")[1]
        verify(pod["metadata"]["uid"] == b["worker_pod_uid"] and
               pod["spec"]["nodeName"] == b["node_id"] and not pod["metadata"].get("deletionTimestamp")
               and status["ready"] and status["imageID"] == b["worker_image"] and
               re.fullmatch("[0-9a-f]{64}", container), "wrong local Worker identity")
        return dict(workerPod=pod["metadata"]["name"], workerPodUid=b["worker_pod_uid"],
                    workerPool=b["worker_pool"], workerNamespace=self.space, nodeName=b["node_id"]), container

    def template(self, end):
        b = self.b
        t = self.ate(end, "get", "actor-template", b["template_id"])
        box, = t["containers"]
        cap = b.get("container_mib", 0) << 20
        check(all(t["metadata"][k] == v for k, v in self.ref.items()) and
              t["metadata"]["uid"] == b["template_uid"] and
              t["status"]["goldenSnapshotStatus"]["goldenTag"] ==
              dict(name=b["template_uid"], atespace=self.space) and
              t["snapshotConfig"]["preferredFidelity"] == "SNAPSHOT_FIDELITY_MEMORY" and
              t["resources"]["limits"] == dict(cpuMillicores=str(b["cpu_milli"]),
                                               memoryBytes=str(b["memory_mib"] << 20)) and
              box["image"] == b["guest_image"] and (not self.kata or box["name"] == "guest") and
              box.get("resources", {}) == ({"limits": {"memoryBytes": str(cap)}} if cap else {}) and
              box["volumeMounts"] == [{"name": "work", "mountPath": "/tmp"}] and
              t["volumes"] == [{"name": "work", "durableDir": {}}],
              "template identity, image, limits or storage mismatch", "template_binding_missing")

    def activation(self, status):
        a = status["workerAssignment"]
        verify(status["state"] == "ACTOR_STATE_RUNNING" and status["assignedNode"] == self.b["node_id"]
               and all(a[k] == v for k, v in self.pod.items()) and a["workerEpoch"] == self.epoch
               and a["sandboxRuntime"] == self.runtime and a["actorActivationUid"], "wrong assignment")
        return a["actorActivationUid"]

    def inspect(self, end, uid):
        b = self.b
        verify(self.worker(end) == (self.pod, self.container), "Worker changed")
        suffix = f"/pod{b['worker_pod_uid']}/{self.container}/{uid}"
        matches = []
        for directory in Path("/sys/kernel/debug/kvm").glob("[0-9]*-*"):
            tid, fd = map(int, directory.name.split("-"))
            task = Path("/proc") / str(tid)
            try:
                group = (task / "cgroup").read_text().strip()
            except FileNotFoundError:
                continue
            if group.startswith("0::/") and group.endswith(suffix):
                matches.append((task, tid, fd, group[3:]))
        verify(len(matches) == 1, "expected one local KVM for actor")
        task, tid, fd, group = matches[0]
        pid = int(re.search(r"(?m)^Tgid:\s*(\d+)$", (task / "status").read_text())[1])
        proc = Path("/proc") / str(pid)
        exe = proc / "exe"
        with exe.open("rb") as f:
            digest = hashlib.file_digest(f, "sha256").hexdigest()
        verify((task / "comm").read_text().strip() == "vmm" and (proc / "task" / str(tid)).is_dir()
               and os.readlink(proc / "fd" / str(fd)) == "anon_inode:kvm-vm"
               and os.readlink(exe).endswith(f"/actors/{uid}/sandbox-assets/cloud-hypervisor")
               and digest == b["vmm_sha256"], "invalid VMM or KVM association")
        argv = (proc / "cmdline").read_bytes().rstrip(b"\0").decode().split("\0")
        api = argv[argv.index("--api-socket") + 1]
        verify(api in (f"/run/vc/vm/{uid}/clh-api.sock", f"/run/vc/vm/{uid}/clh-api-restore.sock"),
               "unexpected VMM socket")
        info = json.loads(run(end, "curl", "-q", "-fsS", "--noproxy", "*", "--max-time", "3",
                              "--unix-socket", str(proc / "root") + api, "http://localhost/api/v1/vm.info"))
        cg = Path("/sys/fs/cgroup") / group.lstrip("/")
        cpu, period = map(int, (cg / "cpu.max").read_text().split())
        cpus = info["config"]["cpus"]
        vcpus = []
        for f in (proc / "fd").iterdir():
            try:
                link = os.readlink(f)
            except FileNotFoundError:
                continue
            if link.startswith("anon_inode:kvm-vcpu:"):
                vcpus.append(int(link.rsplit(":", 1)[1]))
        n = b["cpu_milli"] // 1000
        verify(info["state"] == "Running" and info["config"]["memory"]["size"] ==
               info["memory_actual_size"] == b["memory_mib"] << 20 and
               cpus["boot_vcpus"] == cpus["max_vcpus"] == n and cpu == n * period and
               sorted(vcpus) == list(range(n)), "actual resources differ")
        proof = dict(worker_uid=b["worker_pod_uid"], container_id=self.container, vmm_sha256=digest,
                     kvm_fd=fd, vcpu_fds=sorted(vcpus), cpu_max=[cpu, period], cpus=cpus,
                     memory_bytes=info["memory_actual_size"], memory_high=(cg / "memory.high").read_text().strip(),
                     memory_max=(cg / "memory.max").read_text().strip())
        verify(proof["memory_high"] == str(self.memory_high), "Worker memory protection mismatch")
        if self.kata:
            proof["kata"] = self.kata.read(end, uid, pid, b["container_mib"] << 20)
        return dict(node_id=b["node_id"], pid=[pid], tids=[tid], cgroup_path=group, observer_trusted=True,
                    cpu_milli=b["cpu_milli"], vcpu_count=n, memory_mib=b["memory_mib"], payload=proof)
