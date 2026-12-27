"""Private Unix RPC bridge between Bindu and the synchronous E2B SDK."""

import argparse
import fcntl
import hashlib
import json
import os
import re
import shlex
import signal
import socketserver
import ssl
import threading
import time
from dataclasses import dataclass, field
from importlib.metadata import version
from pathlib import Path
from urllib.parse import urlsplit

import httpx
import yaml
from e2b import CommandExitException, Sandbox, TimeoutException
from kuasar_e2b.protocol import PROTOCOL_VERSION, BridgeError, failure, parse_deadline, success

from observer import local_vmm, node_id

OUTPUT_LIMIT = 256 * 1024
RELEASE_FILE = Path("/usr/local/services/cubetoolbox/VERSION.txt")


def digest(value):
    return hashlib.sha256(value.encode()).hexdigest()


def binding(config):
    e, b = config["e2b"], config["cubesandbox"]
    fields = [e["api_endpoint"], e["api_key_file"], b["proxy_domain"], b["ca_file"],
              b["template_id"], b["node_id"], b["agent_sha256"], b["cpu_milli"],
              b["memory_mib"], e["timeout_seconds"]]
    return digest("\0".join(map(str, fields)))


def run(box, argv, timeout):
    if (not isinstance(argv, list) or not argv or
            not all(isinstance(arg, str) and "\0" not in arg for arg in argv)):
        raise BridgeError("admission_denied", "invalid command argv")
    if argv[0] == "sandbox-bench-agent":
        argv = ["/usr/local/bin/sandbox-bench-agent", *argv[1:]]
    start = time.monotonic()
    try:
        result = box.commands.run(shlex.join(argv), timeout=timeout, request_timeout=timeout)
    except CommandExitException as error:
        result = error
    if type(result.exit_code) is not int:
        raise BridgeError("platform_error", "missing exit status")
    out, err = result.stdout.encode(), result.stderr.encode()
    return {
        "sandbox_id": box.sandbox_id, "exit_code": result.exit_code,
        "duration_ms": (time.monotonic() - start) * 1000,
        "stdout": out[:OUTPUT_LIMIT].decode(errors="ignore"),
        "stderr": err[:OUTPUT_LIMIT].decode(errors="ignore"),
        "truncated": max(len(out), len(err)) > OUTPUT_LIMIT,
    }


@dataclass
class Session:
    box: object
    key: str
    lock: threading.Lock = field(default_factory=threading.Lock)
    paused: bool = False
    verified: bool = False


class Bridge:
    def __init__(self, config, state):
        self.e, self.b = config["e2b"], config["cubesandbox"]
        self.state = state
        self.state.mkdir(parents=True, mode=0o700, exist_ok=True)
        self.lockfile = (self.state / ".lock").open("a")
        fcntl.flock(self.lockfile, fcntl.LOCK_EX | fcntl.LOCK_NB)
        if node_id() != self.b["node_id"]:
            raise ValueError("unexpected local node")
        endpoint = self.e["api_endpoint"]
        url = urlsplit(endpoint)
        if (url.username or url.password or url.query or url.fragment or not url.hostname
                or url.path not in ("", "/") or not (url.scheme == "https" or
                url.scheme == "http" and url.hostname in ("127.0.0.1", "::1", "localhost"))):
            raise ValueError("expected HTTPS or loopback CubeAPI")
        secret = Path(self.e["api_key_file"]).read_text().strip()
        if not secret:
            raise ValueError("empty credential file")
        os.environ["SSL_CERT_FILE"] = self.b["ca_file"]
        for key in ("E2B_DEBUG", "E2B_SANDBOX_URL", "E2B_DOMAIN", "E2B_API_URL"):
            os.environ.pop(key, None)
        self.opts = dict(api_key=secret, api_url=endpoint, domain=self.b["proxy_domain"])
        self.api = httpx.Client(base_url=endpoint, headers={"X-API-Key": secret}, trust_env=False,
                                verify=ssl.create_default_context(cafile=self.b["ca_file"]))
        self.ttl = self.e["timeout_seconds"]
        release = dict(line.split("=", 1) for line in RELEASE_FILE.read_text().splitlines() if "=" in line)
        self.version = {"version": release["git_commit"], "release": release["release_version"],
                        "sdk_version": version("e2b"), "components": {
                            "binding_sha256": binding(config), "node_id": node_id(),
                            "kernel": os.uname().release, "agent_sha256": self.b["agent_sha256"]}}
        self.guard = threading.Lock()
        self.sessions = {}
        self.keys = {}
        self.deleted = set()
        self.uncertain = set()
        for intent in self.state.glob("*.json"):
            if re.fullmatch(r"[0-9a-f]{64}", intent.stem):
                self.uncertain.add(intent.stem)
        if self.uncertain:
            self.reconcile()

    def get(self, sid, timeout):
        result = self.api.get("/sandboxes/" + sid, timeout=timeout)
        if result.status_code == 404:
            return None
        result.raise_for_status()
        return result.json()

    def check_route(self, box, sid):
        if (not re.fullmatch(r"[A-Za-z0-9_-]+", sid) or box.sandbox_id != sid or
                box.get_host(49983) != f"49983-{sid}." + self.b["proxy_domain"]):
            raise BridgeError("placement_route_missing", "wrong sandbox ID or CubeProxy domain")

    def create(self, params):
        template, key = params.get("template_id"), params.get("idempotency_key")
        if template != self.b["template_id"] or not key:
            raise BridgeError("template_binding_missing", "template or idempotency key missing")
        # Exclusive, persistent intent. A lost response never causes a second
        # Create. Keep uncertain calls for reconciliation even across restart.
        tag = digest(key)
        record = self.state / (tag + ".json")
        with self.guard:
            if key in self.keys:
                return {"sandbox_id": self.keys[key]}
            try:
                with record.open("x") as file:
                    json.dump({"request_id": params["request_id"], "status": "requested"}, file)
            except FileExistsError:
                raise BridgeError("admission_denied", "previous create intent requires reconciliation")
        box = None
        try:
            box = Sandbox.create(template=template, metadata={"bindu_request": tag},
                                 allow_internet_access=False, timeout=self.ttl,
                                 request_timeout=parse_deadline(params["deadline"]), **self.opts)
            sid = box.sandbox_id
            self.check_route(box, sid)
            parse_deadline(params["deadline"])
            record.write_text(json.dumps({"request_id": params["request_id"], "sandbox_id": sid,
                                          "status": "created"}))
            with self.guard:
                self.keys[key] = sid
                self.sessions[sid] = Session(box, key)
            return {"sandbox_id": sid, "new": True}
        except Exception:
            with self.guard:
                self.uncertain.add(tag)
            if box is not None:
                box.kill(request_timeout=15)
            self.reconcile()
            raise

    def reconcile(self):
        # Re-check ambiguous creates on shutdown and on restart. Never delete
        # a resource solely matched by name, or re-execute the original call.
        with self.guard:
            tags = self.uncertain.copy()
        if not tags:
            return
        rows = self.api.get("/sandboxes", timeout=10).raise_for_status().json()
        for row in rows:
            sid = row.get("sandboxID", "")
            if ((row.get("metadata") or {}).get("bindu_request") in tags
                    and row.get("templateID") == self.b["template_id"]
                    and re.fullmatch(r"[A-Za-z0-9_-]+", sid)):
                result = self.api.delete("/sandboxes/" + sid, timeout=15)
                if result.status_code != 404:
                    result.raise_for_status()

    def kill(self, session, sid, timeout):
        # Caller owns the per-session lock. Wait for control-plane removal.
        until = time.monotonic() + timeout
        session.box.kill(request_timeout=timeout)
        while True:
            left = until - time.monotonic()
            if left <= 0:
                raise BridgeError("cleanup_failed", "sandbox still visible")
            if self.get(sid, left) is None:
                break
            time.sleep(0.1)
        with self.guard:
            self.sessions.pop(sid, None)
            self.keys.pop(session.key, None)
            self.deleted.add(sid)
        return {"deleted": True, "sandbox_id": sid}

    def inspect(self, session, sid, deadline):
        data = self.get(sid, parse_deadline(deadline))
        if not data or data.get("sandboxID") != sid or data.get("state") != "running":
            raise BridgeError("admission_denied", "no running sandbox")
        if not session.verified:
            proof = run(session.box, ["sha256sum", "/usr/local/bin/sandbox-bench-agent"],
                        parse_deadline(deadline))
            if proof["exit_code"] or proof["stdout"].split()[:1] != [self.b["agent_sha256"]]:
                raise BridgeError("template_binding_missing", "guest agent digest mismatch")
            session.verified = True
        result = {"sandbox_id": sid, "template_id": data["templateID"],
                  "state": data["state"], "vcpu_count": data["cpuCount"],
                  "cpu_milli": data.get("cpuMilli", 0), "memory_mib": data["memoryMB"]}
        result.update(local_vmm(sid, data["cpuCount"]))
        return result

    def dispatch(self, method, params):
        if params.get("protocol_version") != PROTOCOL_VERSION:
            raise BridgeError("platform_error", "protocol mismatch")
        deadline = params["deadline"]
        parse_deadline(deadline)
        if method == "version":
            return self.version
        if method == "create":
            return self.create(params)
        sid = params["sandbox_id"]
        with self.guard:
            if method == "kill" and sid in self.deleted:
                return {"deleted": True}
            session = self.sessions.get(sid)
        if not session:
            raise BridgeError("placement_route_missing", "unknown sandbox")
        with session.lock:
            timeout = parse_deadline(deadline)
            if method == "kill":
                return self.kill(session, sid, timeout)
            if method == "connect_resume":
                if not session.paused:
                    raise BridgeError("admission_denied", "not paused")
                box = Sandbox.connect(sid, timeout=self.ttl, request_timeout=timeout, **self.opts)
                self.check_route(box, sid)
                session.box, session.paused, session.verified = box, False, False
                return {"sandbox_id": sid}
            if session.paused:
                raise BridgeError("admission_denied", "paused sandbox needs explicit resume")
            if method == "pause":
                # All execs are foreground, scoped by this same per-sandbox lock.
                session.box.pause(request_timeout=timeout)
                session.paused = True
                if (self.get(sid, parse_deadline(deadline)) or {}).get("state") != "paused":
                    raise BridgeError("platform_error", "pause not observed")
                return {}
            if method == "exec":
                return run(session.box, params["command"], timeout)
            if method == "info":
                return self.inspect(session, sid, deadline)
        raise BridgeError("capability_unsupported", "unknown bridge method")

    def close(self):
        for session in list(self.sessions.values()):
            try:
                session.box.kill(request_timeout=15)
            except Exception:
                print("cleanup_failed", session.box.sandbox_id, flush=True)
        if self.uncertain:
            for delay in (0, 1, 3):
                time.sleep(delay)
                self.reconcile()
        print(json.dumps({"active_sessions_at_shutdown": len(self.sessions),
                          "deleted": len(self.deleted), "uncertain_creates": len(self.uncertain)}), flush=True)
        self.api.close()
        self.lockfile.close()


class Handler(socketserver.StreamRequestHandler):
    def handle(self):
        self.request.settimeout(10)
        request_id = None
        try:
            msg = json.loads(self.rfile.readline(1 << 20))
            request_id = msg["id"]
            if msg.get("jsonrpc") != "2.0" or not request_id:
                raise BridgeError("platform_error", "invalid JSON-RPC request")
            response = success(request_id, self.server.bridge.dispatch(msg["method"], msg["params"]))
        except BridgeError as error:
            response = failure(request_id, error)
        except (TimeoutException, TimeoutError, httpx.TimeoutException):
            response = failure(request_id, BridgeError("timeout", "command or transport timed out"))
        except Exception as error:
            # SDK error bodies can include response headers, secrets or input.
            response = failure(request_id, BridgeError("platform_error", type(error).__name__))
        try:
            self.wfile.write(json.dumps(response).encode() + b"\n")
        except (BrokenPipeError, ConnectionResetError):
            if response.get("result", {}).get("new") and msg["method"] == "create":
                sid = response["result"]["sandbox_id"]
                bridge = self.server.bridge
                with bridge.guard:
                    session = bridge.sessions.get(sid)
                if session:
                    with session.lock:
                        bridge.kill(session, sid, 15)


class Server(socketserver.ThreadingUnixStreamServer):
    request_queue_size = 128


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--experiment", required=True, type=Path)
    parser.add_argument("--state", required=True, type=Path)
    args = parser.parse_args()
    os.umask(0o077)
    platform = yaml.safe_load(args.experiment.read_text())["sandbox_platform"]
    providers = platform["providers"]
    default = platform.get("default_provider") or (
        next(iter(providers)) if len(providers) == 1 else "kuasar")
    config = providers[default]
    if config["type"] != "cubesandbox" or not config["enabled"]:
        raise SystemExit("enabled cubesandbox provider required")
    sock = Path(config["e2b"]["bridge_uds"])
    sock.parent.mkdir(parents=True, mode=0o700, exist_ok=True)
    bridge = Bridge(config, args.state)
    with Server(str(sock), Handler) as server:
        server.bridge = bridge
        sock.chmod(0o600)
        signal.signal(signal.SIGTERM, lambda *_: threading.Thread(target=server.shutdown).start())
        try:
            server.serve_forever()
        finally:
            server.server_close()
            bridge.close()
            sock.unlink(missing_ok=True)


if __name__ == "__main__":
    main()
