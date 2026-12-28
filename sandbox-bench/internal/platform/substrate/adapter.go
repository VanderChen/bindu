// Package substrate binds an Agent Substrate microVM template to one local
// Worker. The transport is shared with other Unix bridges. No E2B SDK is used.
package substrate

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"sandbox-bench/internal/config"
	"sandbox-bench/internal/platform"
	"sandbox-bench/internal/platform/e2b"
)

const Name = "substrate"

type Adapter struct {
	cfg    config.ProviderConfig
	bridge e2b.Bridge
}

var _ platform.SandboxPlatform = (*Adapter)(nil)

var (
	actorID     = regexp.MustCompile(`^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$`)
	containerID = regexp.MustCompile(`^[a-f0-9]{64}$`)
)

func New(p config.ProviderConfig, bridge e2b.Bridge) *Adapter {
	return &Adapter{cfg: p, bridge: bridge}
}

func (a *Adapter) Name() string { return Name }

func (a *Adapter) Capabilities(context.Context) (platform.PlatformCapabilities, error) {
	return platform.PlatformCapabilities{
		Create: true, Execute: true, Probe: true, Delete: true, Pause: true, ConnectResume: true,
		TemplateResourceBinding: true,
		VerifiedNodeInventory:   a.online() && a.cfg.NodeObserver.Enabled && a.cfg.NodeObserver.Trusted,
		NUMAControlScope:        platform.ScopeNone, NUMAVerification: platform.VerificationUnconfigured,
	}, nil
}

func (a *Adapter) online() bool {
	return a.bridge != nil && a.cfg.Enabled && a.cfg.Type == Name && a.cfg.Substrate != nil
}

func reject(op string, class platform.ErrorClass, message string) error {
	return platform.NewError(class, op, Name, errors.New(message))
}

// Both ends bind to the same immutable template, node and software. Include the
// binding on every request so a stale or replaced socket cannot adopt a handle.
func binding(p config.ProviderConfig) string {
	b := p.Substrate
	fields := []string{p.AggregateRelease, b.Atespace, b.WorkerPool, b.WorkerPodUID, b.NodeID, b.TemplateID, b.TemplateUID,
		strconv.Itoa(b.CPUMilli), strconv.Itoa(b.MemoryMiB), strconv.Itoa(b.ContainerMiB),
		b.AgentSHA256, b.GuestImage, b.WorkerImage, b.VMMSHA256}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(fields, "\x00"))))
}

func (a *Adapter) Version(ctx context.Context) (platform.PlatformVersion, error) {
	if a.bridge == nil {
		return platform.PlatformVersion{Provider: Name, Version: "offline"}, nil
	}
	if !a.online() {
		return platform.PlatformVersion{}, reject("version", platform.ErrAdmissionDenied, "inactive provider")
	}
	v, err := a.bridge.Version(ctx)
	if err != nil {
		return v, e2b.WrapError(Name, "version", err)
	}
	v.Provider = Name
	if v.Release != a.cfg.AggregateRelease || v.Components["guest_protocol"] != "ateenv.v1alpha" ||
		v.Components["binding_sha256"] != binding(a.cfg) || v.Components["worker_pod_uid"] != a.cfg.Substrate.WorkerPodUID {
		return v, reject("version", platform.ErrAdmissionDenied, "Substrate release, protocol or Worker binding mismatch")
	}
	return v, nil
}

func (a *Adapter) Validate(_ context.Context, s platform.SandboxSpec) error {
	if !a.online() || s.RequestID == "" || s.IdempotencyKey == "" || !a.cfg.NodeObserver.Enabled || !a.cfg.NodeObserver.Trusted {
		return reject("validate", platform.ErrAdmissionDenied, "active provider, trusted observer and request identity required")
	}
	if len(s.Mounts) != 0 || (s.Placement.Mode != "" && s.Placement.Mode != "platform_default") {
		return reject("validate", platform.ErrCapabilityUnsupported, "mount and NUMA overrides are unsupported")
	}
	b := a.cfg.Substrate
	if (s.TemplateRef != "" && s.TemplateRef != b.TemplateID) || s.Resources.VCPUCount <= 0 ||
		b.CPUMilli%1000 != 0 || s.Resources.VCPUCount != b.CPUMilli/1000 || s.Resources.MemoryMiB != b.MemoryMiB ||
		s.GuestAgentVersion != "v1" {
		return reject("validate", platform.ErrTemplateBindingMissing, "guest protocol, template or shape differs")
	}
	return nil
}

func (a *Adapter) request(h platform.SandboxHandle) (e2b.BridgeRequest, error) {
	if !a.online() || !actorID.MatchString(h.SandboxID) {
		return e2b.BridgeRequest{}, reject("route", platform.ErrPlacementRouteMissing, "live actor required")
	}
	return e2b.BridgeRequest{SandboxID: h.SandboxID, RequestID: h.RequestID,
		TemplateID: a.cfg.Substrate.TemplateID, PlacementDomainID: binding(a.cfg)}, nil
}

func (a *Adapter) Create(ctx context.Context, s platform.SandboxSpec) (platform.SandboxHandle, error) {
	if err := a.Validate(ctx, s); err != nil {
		return platform.SandboxHandle{}, err
	}
	b := a.cfg.Substrate
	r, err := a.bridge.Create(ctx, e2b.BridgeRequest{RequestID: s.RequestID, IdempotencyKey: s.IdempotencyKey,
		TemplateID: b.TemplateID, PlacementDomainID: binding(a.cfg)})
	if err != nil {
		return platform.SandboxHandle{}, e2b.WrapError(Name, "create", err)
	}
	if !actorID.MatchString(r.SandboxID) || !actorID.MatchString(r.ExecutionID) || r.TemplateID != b.TemplateID || r.State != "running" {
		return platform.SandboxHandle{}, reject("create", platform.ErrAdmissionDenied, "expected a resumed actor of the pinned template")
	}
	return platform.SandboxHandle{SandboxID: r.SandboxID, RequestID: s.RequestID}, nil
}

func (a *Adapter) Execute(ctx context.Context, h platform.SandboxHandle, cmd platform.ExecRequest) (platform.ExecResult, error) {
	req, err := a.request(h)
	if err != nil {
		return platform.ExecResult{}, err
	}
	if len(cmd.Command) == 0 || cmd.Command[0] == "" || cmd.Timeout < 0 {
		return platform.ExecResult{}, reject("execute", platform.ErrAdmissionDenied, "missing executable or negative timeout")
	}
	if cmd.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, cmd.Timeout)
		defer cancel()
	}
	req.Command, req.IdempotencyKey = cmd.Command, cmd.IdempotencyKey
	r, err := a.bridge.Exec(ctx, req)
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if err != nil {
		return platform.ExecResult{}, e2b.WrapError(Name, "execute", err)
	}
	if r.SandboxID != h.SandboxID || r.ExecutionID == "" {
		return platform.ExecResult{}, reject("execute", platform.ErrPlacementRouteMissing, "mismatched actor or missing process ID")
	}
	return platform.ExecResult{ExitCode: r.ExitCode, Stdout: r.Stdout, Stderr: r.Stderr, DurationMS: r.DurationMS, Truncated: r.Truncated}, nil
}

func (a *Adapter) Probe(ctx context.Context, h platform.SandboxHandle) (platform.ProbeResult, error) {
	r, err := a.Execute(ctx, h, platform.ExecRequest{Command: []string{"sandbox-bench-agent", "agent", "probe", "--json"}, Timeout: 20 * time.Second})
	if err != nil {
		return platform.ProbeResult{}, err
	}
	var p struct {
		Protocol   string  `json:"protocol_version"`
		Ready      bool    `json:"ready"`
		Healthy    bool    `json:"healthy"`
		DurationMS float64 `json:"duration_ms"`
	}
	if r.ExitCode != 0 || r.Truncated || json.Unmarshal([]byte(r.Stdout), &p) != nil ||
		p.Protocol != "v1" || !p.Ready || !p.Healthy {
		return platform.ProbeResult{}, reject("probe", platform.ErrProbeFailed, "expected a healthy v1 guest")
	}
	return platform.ProbeResult{Ready: true, TTICompleted: true, GuestDurationMS: p.DurationMS}, nil
}

func (a *Adapter) inspect(ctx context.Context, h platform.SandboxHandle) (e2b.BridgeResponse, error) {
	req, err := a.request(h)
	if err != nil {
		return e2b.BridgeResponse{}, err
	}
	r, err := a.bridge.Info(ctx, req)
	if err != nil {
		return r, e2b.WrapError(Name, "info", err)
	}
	b := a.cfg.Substrate
	if r.SandboxID != h.SandboxID || r.TemplateID != b.TemplateID || r.State != "running" || !actorID.MatchString(r.ExecutionID) ||
		r.CPUMilli != b.CPUMilli || r.VCPUCount != b.CPUMilli/1000 || r.MemoryMiB != b.MemoryMiB {
		return r, reject("info", platform.ErrAdmissionDenied, "actor identity, resource size or running state changed")
	}
	return r, nil
}

func (a *Adapter) Info(ctx context.Context, h platform.SandboxHandle) (platform.SandboxInfo, error) {
	r, err := a.inspect(ctx, h)
	if err != nil {
		return platform.SandboxInfo{}, err
	}
	return platform.SandboxInfo{SandboxID: r.SandboxID, ExecutionID: r.ExecutionID, TemplateID: r.TemplateID, State: r.State,
		VCPUCount: r.VCPUCount, MemoryMiB: r.MemoryMiB, ActualNUMAMode: "unverified", Verification: platform.VerificationUnconfigured}, nil
}

func (a *Adapter) Inventory(ctx context.Context, h platform.SandboxHandle) (platform.SandboxInventory, error) {
	r, err := a.inspect(ctx, h)
	if err != nil {
		return platform.SandboxInventory{}, err
	}
	b := a.cfg.Substrate
	var proof struct {
		WorkerUID   string `json:"worker_uid"`
		ContainerID string `json:"container_id"`
		VMMSHA256   string `json:"vmm_sha256"`
		KVMFD       *int   `json:"kvm_fd"`
	}
	if !a.cfg.NodeObserver.Enabled || !a.cfg.NodeObserver.Trusted || !r.ObserverTrusted || r.NodeID != b.NodeID ||
		len(r.PID) != 1 || r.PID[0] <= 1 || len(r.TIDs) != 1 || r.TIDs[0] <= 1 ||
		json.Unmarshal(r.Payload, &proof) != nil || proof.WorkerUID != b.WorkerPodUID || proof.VMMSHA256 != b.VMMSHA256 ||
		proof.KVMFD == nil || *proof.KVMFD < 0 || !containerID.MatchString(proof.ContainerID) ||
		!path.IsAbs(r.CgroupPath) || path.Clean(r.CgroupPath) != r.CgroupPath ||
		!strings.HasSuffix(r.CgroupPath, "/pod"+proof.WorkerUID+"/"+proof.ContainerID+"/"+h.SandboxID) {
		return platform.SandboxInventory{}, reject("inventory", platform.ErrPlacementVerificationFailed, "incomplete Worker, VMM or KVM proof")
	}
	return platform.SandboxInventory{SandboxID: r.SandboxID, NodeID: r.NodeID, CgroupPath: r.CgroupPath, PID: r.PID,
		TIDs: r.TIDs, Trusted: true, PlacementDomainID: "platform_default"}, nil
}

func (a *Adapter) Pause(ctx context.Context, h platform.SandboxHandle) error {
	req, err := a.request(h)
	if err != nil {
		return err
	}
	return e2b.WrapError(Name, "pause", a.bridge.Pause(ctx, req))
}

func (a *Adapter) ConnectResume(ctx context.Context, id string) (platform.SandboxHandle, error) {
	req, err := a.request(platform.SandboxHandle{SandboxID: id})
	if err != nil {
		return platform.SandboxHandle{}, err
	}
	r, err := a.bridge.ConnectResume(ctx, req)
	if err != nil {
		return platform.SandboxHandle{}, e2b.WrapError(Name, "resume", err)
	}
	if r.SandboxID != id || !actorID.MatchString(r.ExecutionID) || r.TemplateID != req.TemplateID || r.State != "running" {
		return platform.SandboxHandle{}, reject("resume", platform.ErrPlacementRouteMissing, "resumed a different actor or template")
	}
	return platform.SandboxHandle{SandboxID: id}, nil
}

func (a *Adapter) Delete(ctx context.Context, h platform.SandboxHandle) error {
	req, err := a.request(h)
	if err != nil {
		return err
	}
	if err = a.bridge.Kill(ctx, req); err != nil {
		return platform.NewError(platform.ErrCleanupFailed, "delete", Name, e2b.WrapError(Name, "delete", err))
	}
	return nil
}

func (a *Adapter) ForceCleanup(ctx context.Context, h platform.SandboxHandle) error {
	return a.Delete(ctx, h)
}
