package substrate

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"sandbox-bench/internal/config"
	"sandbox-bench/internal/platform"
	"sandbox-bench/internal/platform/e2b"
)

const (
	uid    = "22222222-2222-2222-2222-222222222222"
	active = "33333333-3333-3333-3333-333333333333"
)

type stub struct {
	e2b.Bridge
	version  platform.PlatformVersion
	req      e2b.BridgeRequest
	resp     e2b.BridgeResponse
	err      error
	deadline time.Time
}

func (s *stub) Version(context.Context) (platform.PlatformVersion, error) { return s.version, s.err }
func (s *stub) Info(_ context.Context, r e2b.BridgeRequest) (e2b.BridgeResponse, error) {
	s.req = r
	return s.resp, s.err
}
func (s *stub) Create(c context.Context, r e2b.BridgeRequest) (e2b.BridgeResponse, error) {
	return s.Info(c, r)
}
func (s *stub) ConnectResume(c context.Context, r e2b.BridgeRequest) (e2b.BridgeResponse, error) {
	return s.Info(c, r)
}
func (s *stub) Exec(c context.Context, r e2b.BridgeRequest) (e2b.BridgeResponse, error) {
	s.deadline, _ = c.Deadline()
	return s.Info(c, r)
}
func (s *stub) Pause(_ context.Context, r e2b.BridgeRequest) error { s.req = r; return s.err }
func (s *stub) Kill(_ context.Context, r e2b.BridgeRequest) error  { s.req = r; return s.err }

func fixture() (*Adapter, *stub, platform.SandboxSpec) {
	container := strings.Repeat("f", 64)
	p := config.ProviderConfig{Enabled: true, Type: Name, AggregateRelease: "v1.1.0",
		NodeObserver: config.NodeObserverConfig{Enabled: true, Trusted: true},
		Substrate:    &config.SubstrateConfig{WorkerPodUID: "pod-uid", NodeID: "node-1", TemplateID: "test", VMMSHA256: "digest", CPUMilli: 2000, MemoryMiB: 2048}}
	s := &stub{version: platform.PlatformVersion{Release: p.AggregateRelease, Components: map[string]string{
		"guest_protocol": "ateenv.v1alpha", "worker_pod_uid": "pod-uid", "binding_sha256": binding(p)}},
		resp: e2b.BridgeResponse{SandboxID: uid, ExecutionID: active, TemplateID: "test", State: "running", CPUMilli: 2000,
			VCPUCount: 2, MemoryMiB: 2048, NodeID: "node-1", ObserverTrusted: true, PID: []int{123}, TIDs: []int{129},
			CgroupPath: "/kubepods/podpod-uid/" + container + "/" + uid,
			Payload:    json.RawMessage(`{"worker_uid":"pod-uid","container_id":"` + container + `","kvm_fd":0,"vmm_sha256":"digest"}`)}}
	return New(p, s), s, platform.SandboxSpec{RequestID: "request", IdempotencyKey: "key", GuestAgentVersion: "v1", Resources: platform.ResourceSpec{VCPUCount: 2, MemoryMiB: 2048}}
}

func TestLifecycle(t *testing.T) {
	ctx := context.Background()
	a, s, spec := fixture()
	if _, err := a.Version(ctx); err != nil {
		t.Fatal(err)
	}
	h, err := a.Create(ctx, spec)
	if err != nil || h.SandboxID != uid || s.req.IdempotencyKey != "key" || s.req.PlacementDomainID != binding(a.cfg) {
		t.Fatalf("create: %+v %v", h, err)
	}
	if info, err := a.Info(ctx, h); err != nil || info.ExecutionID != active {
		t.Fatalf("info: %+v %v", info, err)
	}
	if inv, err := a.Inventory(ctx, h); err != nil || !inv.Trusted || inv.NodeID != "node-1" {
		t.Fatalf("inventory: %+v %v", inv, err)
	}
	if err = a.Pause(ctx, h); err != nil || s.req.SandboxID != uid {
		t.Fatal(err)
	}
	if _, err = a.ConnectResume(ctx, uid); err != nil {
		t.Fatal(err)
	}
	s.resp.SandboxID = active
	if _, err = a.ConnectResume(ctx, uid); err == nil {
		t.Fatal("wrong actor resumed")
	}
	s.err = errors.New("not removed")
	if err = a.ForceCleanup(ctx, h); platform.ErrorClassOf(err) != platform.ErrCleanupFailed {
		t.Fatal(err)
	}
	s.err = nil
	if err = a.Delete(ctx, h); err != nil || s.req.SandboxID != uid || s.req.TemplateID != "test" {
		t.Fatal(err)
	}
}

func TestRejectStaleBindingOrWrongShape(t *testing.T) {
	a, s, spec := fixture()
	ctx := context.Background()
	for _, mutate := range []func(*platform.SandboxSpec){
		func(r *platform.SandboxSpec) { r.Resources.MemoryMiB++ }, func(r *platform.SandboxSpec) { r.Resources.VCPUCount-- },
		func(r *platform.SandboxSpec) { r.TemplateRef = "other" }, func(r *platform.SandboxSpec) { r.IdempotencyKey = "" },
		func(r *platform.SandboxSpec) { r.GuestAgentVersion = "v2" }, func(r *platform.SandboxSpec) { r.Placement.Mode = "local" },
	} {
		r := spec
		mutate(&r)
		if _, err := a.Create(ctx, r); err == nil || s.req.RequestID != "" {
			t.Fatal("accepted bad request")
		}
	}
	a.cfg.Substrate.ContainerMiB = 1536
	if _, err := a.Version(ctx); platform.ErrorClassOf(err) != platform.ErrAdmissionDenied {
		t.Fatal("accepted stale socket")
	}
	a.cfg.Substrate.ContainerMiB = 0
	s.resp.State = "suspended"
	if _, err := a.Create(ctx, spec); err == nil {
		t.Fatal("unresumed actor admitted")
	}
	if _, err := New(a.cfg, nil).Create(ctx, spec); err == nil {
		t.Fatal("offline create")
	}
}

func TestRejectMissingPlacement(t *testing.T) {
	a, s, _ := fixture()
	resp := s.resp
	for _, mutate := range []func(*e2b.BridgeResponse){
		func(r *e2b.BridgeResponse) { r.State = "paused" }, func(r *e2b.BridgeResponse) { r.ExecutionID = "" },
		func(r *e2b.BridgeResponse) { r.NodeID = "other" }, func(r *e2b.BridgeResponse) { r.VCPUCount++ },
		func(r *e2b.BridgeResponse) { r.MemoryMiB-- }, func(r *e2b.BridgeResponse) { r.CPUMilli-- },
		func(r *e2b.BridgeResponse) { r.ObserverTrusted = false }, func(r *e2b.BridgeResponse) { r.CgroupPath = "/other/" + uid },
		func(r *e2b.BridgeResponse) { r.PID = nil }, func(r *e2b.BridgeResponse) { r.TIDs = []int{4, 5} },
		func(r *e2b.BridgeResponse) { r.SandboxID = active }, func(r *e2b.BridgeResponse) { r.TemplateID = "other" },
		func(r *e2b.BridgeResponse) { r.Payload = nil }, func(r *e2b.BridgeResponse) {
			r.Payload = []byte(strings.Replace(string(r.Payload), "kvm_fd", "other", 1))
		},
	} {
		s.resp = resp
		mutate(&s.resp)
		if _, err := a.Inventory(context.Background(), platform.SandboxHandle{SandboxID: uid}); err == nil {
			t.Fatalf("admitted %+v", s.resp)
		}
	}
}

func TestProbeAndExec(t *testing.T) {
	ctx := context.Background()
	a, s, _ := fixture()
	h := platform.SandboxHandle{SandboxID: uid}
	good := `{"protocol_version":"v1","ready":true,"healthy":true}`
	for _, tc := range []struct {
		out       string
		status    int
		trunc, ok bool
	}{
		{good, 0, false, true}, {good, 1, false, false}, {good, 0, true, false}, {good + "x", 0, false, false},
		{`{"protocol_version":"v1","ready":true}`, 0, false, false}, {`{"ready":true,"healthy":true}`, 0, false, false},
	} {
		s.resp.Stdout, s.resp.ExitCode, s.resp.Truncated = tc.out, tc.status, tc.trunc
		r, err := a.Probe(ctx, h)
		if (err == nil) != tc.ok || r.TTICompleted != tc.ok {
			t.Fatalf("%+v: %+v %v", tc, r, err)
		}
	}
	cmd := platform.ExecRequest{Command: []string{"sh", "-c", "echo x"}, Timeout: time.Second}
	s.resp.ExitCode, s.resp.Stderr, s.resp.Truncated = 23, "err", true
	r, err := a.Execute(ctx, h, cmd)
	if err != nil || r.ExitCode != 23 || r.Stderr != "err" || !r.Truncated || s.deadline.IsZero() || time.Until(s.deadline) > time.Second {
		t.Fatal(r, err)
	}
	s.resp.ExecutionID = ""
	if _, err = a.Execute(ctx, h, cmd); err == nil {
		t.Fatal("missing process identity")
	}
	s.err = &e2b.BridgeError{Class: "timeout", Message: "token=sensitive"}
	if _, err = a.Execute(ctx, h, cmd); platform.ErrorClassOf(err) != platform.ErrTimeout || strings.Contains(err.Error(), "sensitive") {
		t.Fatal(err)
	}
}
