// Package cubesandbox binds a single immutable Cube template and a local
// Cubelet observer to the shared E2B transport. The bridge holds all secrets.
package cubesandbox

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"sandbox-bench/internal/config"
	"sandbox-bench/internal/platform"
	"sandbox-bench/internal/platform/e2b"
)

const Name = "cubesandbox"

type Adapter struct {
	cfg    config.ProviderConfig
	bridge e2b.Bridge
}

var _ platform.SandboxPlatform = (*Adapter)(nil)

func New(cfg config.ProviderConfig, bridge e2b.Bridge) *Adapter {
	return &Adapter{cfg: cfg, bridge: bridge}
}
func (a *Adapter) Name() string { return Name }
func (a *Adapter) Capabilities(context.Context) (platform.PlatformCapabilities, error) {
	return platform.PlatformCapabilities{Create: true, Execute: true, Probe: true, Delete: true, Pause: true, ConnectResume: true,
		TemplateResourceBinding: true, VerifiedNodeInventory: a.bridge != nil && a.cfg.NodeObserver.Enabled && a.cfg.NodeObserver.Trusted,
		NUMAControlScope: platform.ScopeNone, NUMAVerification: platform.VerificationUnconfigured}, nil
}

// Hash only non-secret attributes. This detects stale sockets after a config
// change, even if both installations use the same release and Python SDK.
func binding(p config.ProviderConfig) string {
	b, e := p.CubeSandbox, p.E2B
	attrs := []string{e.APIEndpoint, e.APIKeyFile, b.ProxyDomain, b.CAFile, b.TemplateID, b.NodeID, b.AgentSHA256,
		fmt.Sprint(b.CPUMilli), fmt.Sprint(b.MemoryMiB), fmt.Sprint(e.TimeoutSeconds)}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(attrs, "\x00"))))
}

func (a *Adapter) Version(ctx context.Context) (platform.PlatformVersion, error) {
	if a.bridge == nil {
		return platform.PlatformVersion{Provider: Name, Version: "offline"}, nil
	}
	v, err := a.bridge.Version(ctx)
	if err != nil {
		return v, e2b.WrapError(Name, "version", err)
	}
	v.Provider = Name
	if a.cfg.CubeSandbox == nil || v.Components["binding_sha256"] != binding(a.cfg) || v.Release != a.cfg.AggregateRelease || v.SDKVersion != a.cfg.E2B.SDKVersion {
		return v, platform.NewError(platform.ErrAdmissionDenied, "version", Name, errors.New("release, SDK or bridge binding mismatch"))
	}
	return v, nil
}

func (a *Adapter) Validate(_ context.Context, s platform.SandboxSpec) error {
	b := a.cfg.CubeSandbox
	if b == nil || a.bridge == nil || !a.cfg.Enabled || s.RequestID == "" || s.IdempotencyKey == "" {
		return platform.NewError(platform.ErrAdmissionDenied, "validate", Name, errors.New("active provider, request ID and idempotency key required"))
	}
	if s.Placement.Mode != "" && s.Placement.Mode != "platform_default" || len(s.Mounts) != 0 {
		return platform.NewError(platform.ErrCapabilityUnsupported, "validate", Name, errors.New("NUMA and mount overrides unsupported"))
	}
	if s.Resources.VCPUCount <= 0 || s.Resources.VCPUCount*1000 != b.CPUMilli || s.Resources.MemoryMiB != b.MemoryMiB || (s.TemplateRef != "" && s.TemplateRef != b.TemplateID) || s.GuestAgentVersion != "v1" {
		return platform.NewError(platform.ErrTemplateBindingMissing, "validate", Name, errors.New("template, resources or guest protocol mismatch"))
	}
	return nil
}
func (a *Adapter) Create(ctx context.Context, s platform.SandboxSpec) (platform.SandboxHandle, error) {
	if err := a.Validate(ctx, s); err != nil {
		return platform.SandboxHandle{}, err
	}
	resp, err := a.bridge.Create(ctx, e2b.BridgeRequest{RequestID: s.RequestID, IdempotencyKey: s.IdempotencyKey, TemplateID: a.cfg.CubeSandbox.TemplateID})
	if err != nil {
		return platform.SandboxHandle{}, e2b.WrapError(Name, "create", err)
	}
	if resp.SandboxID == "" {
		return platform.SandboxHandle{}, platform.NewError(platform.ErrPlatformError, "create", Name, errors.New("empty sandbox ID"))
	}
	return platform.SandboxHandle{SandboxID: resp.SandboxID, RequestID: s.RequestID}, nil
}
func request(h platform.SandboxHandle) e2b.BridgeRequest {
	return e2b.BridgeRequest{SandboxID: h.SandboxID, RequestID: h.RequestID}
}
func (a *Adapter) Execute(ctx context.Context, h platform.SandboxHandle, cmd platform.ExecRequest) (platform.ExecResult, error) {
	if len(cmd.Command) == 0 || h.SandboxID == "" {
		return platform.ExecResult{}, platform.NewError(platform.ErrAdmissionDenied, "execute", Name, errors.New("command and sandbox required"))
	}
	if cmd.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, cmd.Timeout)
		defer cancel()
	}
	req := request(h)
	req.Command, req.IdempotencyKey = cmd.Command, cmd.IdempotencyKey
	resp, err := a.bridge.Exec(ctx, req)
	if err != nil {
		return platform.ExecResult{}, e2b.WrapError(Name, "execute", err)
	}
	if resp.SandboxID != h.SandboxID {
		return platform.ExecResult{}, platform.NewError(platform.ErrPlacementRouteMissing, "execute", Name, errors.New("execution ID mismatch"))
	}
	return platform.ExecResult{ExitCode: resp.ExitCode, Stdout: resp.Stdout, Stderr: resp.Stderr, DurationMS: resp.DurationMS, Truncated: resp.Truncated}, nil
}
func (a *Adapter) Probe(ctx context.Context, h platform.SandboxHandle) (platform.ProbeResult, error) {
	r, err := a.Execute(ctx, h, platform.ExecRequest{Command: []string{"sandbox-bench-agent", "agent", "probe", "--json"}})
	if err != nil {
		return platform.ProbeResult{}, err
	}
	var payload struct {
		Protocol   string  `json:"protocol_version"`
		Ready      bool    `json:"ready"`
		DurationMS float64 `json:"duration_ms"`
	}
	if r.ExitCode != 0 || r.Truncated || json.Unmarshal([]byte(r.Stdout), &payload) != nil || payload.Protocol != "v1" || !payload.Ready {
		return platform.ProbeResult{}, platform.NewError(platform.ErrProbeFailed, "probe", Name, errors.New("expected complete ready v1 guest response and exit 0"))
	}
	return platform.ProbeResult{Ready: true, TTICompleted: true, GuestDurationMS: payload.DurationMS}, nil
}
func (a *Adapter) inspect(ctx context.Context, h platform.SandboxHandle) (e2b.BridgeResponse, error) {
	r, err := a.bridge.Info(ctx, request(h))
	if err != nil {
		return r, e2b.WrapError(Name, "info", err)
	}
	b := a.cfg.CubeSandbox
	if r.SandboxID != h.SandboxID || r.TemplateID != b.TemplateID || r.VCPUCount*1000 != b.CPUMilli || (r.CPUMilli != 0 && r.CPUMilli != b.CPUMilli) || r.MemoryMiB != b.MemoryMiB || r.State != "running" {
		return r, platform.NewError(platform.ErrAdmissionDenied, "info", Name, errors.New("unexpected identity, state or resource allocation"))
	}
	return r, nil
}
func (a *Adapter) Info(ctx context.Context, h platform.SandboxHandle) (platform.SandboxInfo, error) {
	r, err := a.inspect(ctx, h)
	if err != nil {
		return platform.SandboxInfo{}, err
	}
	return platform.SandboxInfo{SandboxID: r.SandboxID, TemplateID: r.TemplateID, ExecutionID: r.ExecutionID, State: r.State, VCPUCount: r.VCPUCount, MemoryMiB: r.MemoryMiB, ActualNUMAMode: "unverified", Verification: platform.VerificationUnconfigured}, nil
}
func (a *Adapter) Inventory(ctx context.Context, h platform.SandboxHandle) (platform.SandboxInventory, error) {
	r, err := a.inspect(ctx, h)
	if err != nil {
		return platform.SandboxInventory{}, err
	}
	if !a.cfg.NodeObserver.Enabled || !a.cfg.NodeObserver.Trusted || !r.ObserverTrusted || r.NodeID != a.cfg.CubeSandbox.NodeID || len(r.PID) != 1 || r.PID[0] <= 1 || r.CgroupPath == "" || r.CgroupPath == "/" {
		return platform.SandboxInventory{}, platform.NewError(platform.ErrPlacementVerificationFailed, "inventory", Name, errors.New("expected one local VMM with matching sandbox, node and cgroup"))
	}
	return platform.SandboxInventory{SandboxID: r.SandboxID, NodeID: r.NodeID, PID: r.PID, TIDs: r.TIDs, CgroupPath: r.CgroupPath, Trusted: true, PlacementDomainID: "platform_default"}, nil
}
func (a *Adapter) Pause(ctx context.Context, h platform.SandboxHandle) error {
	return e2b.WrapError(Name, "pause", a.bridge.Pause(ctx, request(h)))
}
func (a *Adapter) ConnectResume(ctx context.Context, id string) (platform.SandboxHandle, error) {
	r, err := a.bridge.ConnectResume(ctx, e2b.BridgeRequest{SandboxID: id})
	if err != nil {
		return platform.SandboxHandle{}, e2b.WrapError(Name, "resume", err)
	}
	if id == "" || r.SandboxID != id {
		return platform.SandboxHandle{}, platform.NewError(platform.ErrPlacementRouteMissing, "resume", Name, errors.New("sandbox changed across resume"))
	}
	return platform.SandboxHandle{SandboxID: id}, nil
}
func (a *Adapter) Delete(ctx context.Context, h platform.SandboxHandle) error {
	if err := a.bridge.Kill(ctx, request(h)); err != nil {
		return platform.NewError(platform.ErrCleanupFailed, "delete", Name, err)
	}
	return nil
}
func (a *Adapter) ForceCleanup(ctx context.Context, h platform.SandboxHandle) error {
	return a.Delete(ctx, h)
}
