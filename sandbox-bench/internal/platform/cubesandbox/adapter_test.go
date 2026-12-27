package cubesandbox

import (
	"context"
	"errors"
	"sandbox-bench/internal/config"
	"sandbox-bench/internal/platform"
	"sandbox-bench/internal/platform/e2b"
	"strings"
	"testing"
)

type stub struct {
	e2b.Bridge
	resp e2b.BridgeResponse
	err  error
}

func (s *stub) Info(context.Context, e2b.BridgeRequest) (e2b.BridgeResponse, error) {
	return s.resp, s.err
}
func (s *stub) Exec(context.Context, e2b.BridgeRequest) (e2b.BridgeResponse, error) {
	return s.resp, s.err
}
func (s *stub) ConnectResume(context.Context, e2b.BridgeRequest) (e2b.BridgeResponse, error) {
	return s.resp, s.err
}
func (s *stub) Kill(context.Context, e2b.BridgeRequest) error { return s.err }
func cfg() config.ProviderConfig {
	return config.ProviderConfig{Enabled: true, Type: Name, CubeSandbox: &config.CubeSandboxConfig{TemplateID: "tpl-test", CPUMilli: 2000, MemoryMiB: 2048, NodeID: "cpu"}, NodeObserver: config.NodeObserverConfig{Enabled: true, Trusted: true}}
}
func TestBindingAndPlacement(t *testing.T) {
	ctx := context.Background()
	shape := platform.SandboxSpec{Resources: platform.ResourceSpec{VCPUCount: 2, MemoryMiB: 2048}, RequestID: "id", IdempotencyKey: "idem", GuestAgentVersion: "v1"}
	resp := e2b.BridgeResponse{SandboxID: "a", TemplateID: "tpl-test", VCPUCount: 2, CPUMilli: 2000, MemoryMiB: 2048, State: "running", NodeID: "cpu", PID: []int{88}, CgroupPath: "/cube/1", ObserverTrusted: true}
	b := &stub{resp: resp}
	p := New(cfg(), b)
	h := platform.SandboxHandle{SandboxID: "a"}
	if err := p.Validate(ctx, shape); err != nil {
		t.Fatal(err)
	}
	shape.Resources.MemoryMiB = 2000
	if _, err := p.Create(ctx, shape); platform.ErrorClassOf(err) != platform.ErrTemplateBindingMissing {
		t.Fatalf("wrong memory admitted: %v", err)
	}
	if _, err := p.Inventory(ctx, h); err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*e2b.BridgeResponse){
		func(r *e2b.BridgeResponse) { r.ObserverTrusted = false },
		func(r *e2b.BridgeResponse) { r.PID = nil },
		func(r *e2b.BridgeResponse) { r.NodeID = "other" },
		func(r *e2b.BridgeResponse) { r.CgroupPath = "/" },
		func(r *e2b.BridgeResponse) { r.CPUMilli = 1000 },
		func(r *e2b.BridgeResponse) { r.CPUMilli = 0 },
		func(r *e2b.BridgeResponse) { r.MemoryMiB = 2000 },
		func(r *e2b.BridgeResponse) { r.State = "paused" },
		func(r *e2b.BridgeResponse) { r.SandboxID = "b" },
	} {
		b.resp = resp
		mutate(&b.resp)
		if _, err := p.Inventory(ctx, h); err == nil {
			t.Fatalf("accepted %+v", b.resp)
		}
	}
	if _, err := p.ConnectResume(ctx, h.SandboxID); err == nil {
		t.Fatal("accepted a different sandbox")
	}
}
func TestProbeAndCommandErrors(t *testing.T) {
	ctx := context.Background()
	h := platform.SandboxHandle{SandboxID: "a"}
	b := &stub{}
	p := New(cfg(), b)
	good := `{"protocol_version":"v1","ready":true}`
	for _, tc := range []struct {
		data          string
		code          int
		truncated, ok bool
	}{
		{good, 0, false, true}, {good, 1, false, false}, {good, 0, true, false}, {`{"ready":true}`, 0, false, false}, {`{"protocol_version":"v1","ready":false}`, 0, false, false}, {good + " garbage", 0, false, false},
	} {
		b.resp = e2b.BridgeResponse{SandboxID: "a", Stdout: tc.data, ExitCode: tc.code, Truncated: tc.truncated}
		pr, err := p.Probe(ctx, h)
		if (err == nil) != tc.ok || pr.TTICompleted != tc.ok {
			t.Fatalf("%+v: %+v %v", tc, pr, err)
		}
	}
	b.err = &e2b.BridgeError{Class: "timeout", Message: "token=sensitive"}
	if _, err := p.Probe(ctx, h); platform.ErrorClassOf(err) != platform.ErrTimeout || strings.Contains(err.Error(), "sensitive") {
		t.Fatalf("unsafe error: %v", err)
	}
	b.err = errors.New("not deleted")
	if err := p.Delete(ctx, h); platform.ErrorClassOf(err) != platform.ErrCleanupFailed {
		t.Fatal(err)
	}
}
