# Agent Substrate microVM provider

Use the [example experiment](../../examples/substrate.yaml) on a dedicated Linux
cgroup v2 node with local access to procfs, KVM debugfs and the Worker. Set up
one exclusive atespace with a single microVM Worker and an ActorTemplate whose
memory golden snapshot is complete. The template must mount durableDir `work`
at `/tmp`, expose ate-env-guest on port 80 and contain the v1
`/usr/local/bin/sandbox-bench-agent`. Record the actual Pod and template UIDs,
images by digest, release, VMM and agent hashes. The pool image includes the
release tag and digest. The config's image fields use digest references.
`container_mib: 0` means no explicit container override. Any positive limit is
a separate profile and requires a matching template and guest cgroup proof.

If a capped guest hides cgroupfs, run the bridge with both
`--kata-stats /absolute/path/to/helper` and `--kata-stats-sha256 DIGEST`.
Use an operator-owned, read-only observer built against the Worker's Kata
client. It takes the verified VMM PID and Actor UID, checks the VMM identity
and queries StatsContainer for the template's only container, `guest`.
It must print one JSON object with string fields `pid`, `actor_uid`,
`container` (`c_guest`) and integer fields `current`, `limit`, `peak` (bytes)
and `failcnt`. The bridge pins the executable digest, checks the limit on
every placement observation and records the proof. A visible guest cgroup
must also agree. With hidden cgroupfs, only the unified namespace root
(`0::/`) is accepted. The resulting proof covers the named container.
Limits on hidden ancestors and subgroups cannot be independently verified.
Missing evidence prevents workload execution.

Run the release-matched `kubectl-ate` and `kubectl` with an external
`KUBECONFIG`. Keep curl on PATH. The local bridge shares the JSON-RPC envelope
with the other providers. Generate the guest client outside the checkout. The
following commands assume the module directory, an isolated Python 3.11+
environment and a v1.1.0 Substrate checkout in `$SUBSTRATE`.

```sh
uv pip install --python "$PY" grpcio==1.78.0 grpcio-tools==1.78.0 protobuf==6.33.6 PyYAML==6.0.2 pytest
PROTO="$SUBSTRATE/internal/proto/ateenv/v1alpha"
echo "2c2f7350d44d1c09d7d699e359b52aabed9546dff22e3377d92c908fe42977f0  $PROTO/guest.proto" | sha256sum -c -
GEN=$(mktemp -d)
"$PY" -m grpc_tools.protoc -I "$PROTO" --python_out="$GEN" --grpc_python_out="$GEN" "$PROTO/guest.proto"
export PYTHONPATH="$PWD/bridge:$PWD/bridge/kuasar_e2b/src:$GEN"
"$PY" -m pytest bridge/substrate
install -d -m 700 /run/bindu-substrate
"$PY" -m substrate.server --experiment "$CONFIG" --state "$FRESH_STATE"
```

Use a fresh owner-only state directory name for each invocation. From another
terminal run the real conformance test before benchmarking.

```sh
BINDU_CONFORMANCE="$CONFIG" go test -tags=e2e -count=1 -timeout 16m -v -run '^TestProviderConformance$' ./tests/e2e
```

Stop the bridge with SIGTERM after the controller exits. Check its exit status,
`events.jsonl`, Actor inventory, local KVM and snapshot cleanup. Failed creates
are never retried. A lost response with no confirmed UID requires independent
reconciliation. The v1.1.0 delete API is name based, so the atespace must have
a single writer. Only the owner of the private socket may submit commands.
The loopback proxy also requires a trusted, exclusive host.

The controller measures creation through the first successful probe. It checks
the guest build and local VMM before warmup, then validates sandbox identity,
activation, KVM and shape around scoring. Command timeouts cover both RPCs,
and stdout and stderr are each limited to 256 KiB. NUMA overrides, remote
placement, active neighbors in the matrix and pressure beyond L0 are unsupported.
For WL-MIX storage audits, pass `--audit-mix-files` to the bridge. It records
file sizes after scoring, before deletion. Check every expected file in the
event log separately. A failed audit does not suppress cleanup.
