//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"sandbox-bench/internal/config"
	"sandbox-bench/internal/controller"
	"sandbox-bench/internal/domain"
	"sandbox-bench/internal/platform"
	"sandbox-bench/internal/providers"
	"sandbox-bench/internal/workload"
)

// A real platform is used only when explicitly configured. This test never
// substitutes Fake if its provider fails to connect.
func TestProviderConformance(t *testing.T) {
	path := os.Getenv("BINDU_CONFORMANCE")
	if path == "" {
		t.Skip("set BINDU_CONFORMANCE to a dedicated target experiment")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	if err = cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	if err = cfg.ValidateObserverAdmission(); err != nil {
		t.Fatal(err)
	}
	p, err := providers.Open(context.Background(), cfg, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mix, _ := workload.BuiltinVersion("WL-MIX", workload.VersionV2)
	shape := platform.ResourceSpec{VCPUCount: cfg.Matrix.VCPUCounts[0], MemoryMiB: cfg.Guest.MemoryMiB}
	platform.RunConformance(t, func() platform.SandboxPlatform { return p }, platform.ConformanceOptions{
		Spec: platform.SandboxSpec{Resources: shape, GuestAgentVersion: "v1", ContentHash: mix.InputHash, Timeout: 12 * time.Minute},
		GuestChecks: func(t *testing.T, ctx context.Context, p platform.SandboxPlatform, h platform.SandboxHandle) {
			g := controller.SPIGuest{Provider: p, Timeout: time.Duration(cfg.Execution.TimeoutSeconds) * time.Second}
			kernel, err := p.Execute(ctx, h, platform.ExecRequest{Command: []string{"uname", "-r"}, Timeout: 10 * time.Second})
			if err != nil || kernel.ExitCode != 0 || kernel.Truncated {
				t.Fatalf("kernel: %v", err)
			}
			if expected := os.Getenv("BINDU_GUEST_KERNEL"); expected != "" && strings.TrimSpace(kernel.Stdout) != expected {
				t.Fatalf("unexpected guest kernel %q", kernel.Stdout)
			}
			t.Logf("guest_kernel=%s", strings.TrimSpace(kernel.Stdout))
			cell := controller.Cell{ID: "conformance", VCPUCount: shape.VCPUCount, Workload: config.WorkloadConfig{ID: mix.ID, Version: mix.Version, CacheState: mix.CacheState}}
			task, metrics, err := g.RunWorkload(ctx, h, cell, "conformance-mix")
			if err != nil || task.TaskID != "conformance-mix" || task.GuestVCPUCount != shape.VCPUCount {
				t.Fatalf("WL-MIX: %+v %v", task, err)
			}
			if err = workload.VerifyMixV2(task, metrics, mix.CacheState); err != nil {
				t.Fatal(err)
			}
			artifact, err := p.Execute(ctx, h, platform.ExecRequest{Command: []string{"cat", "/tmp/sandbox-bench-agent/conformance-mix/artifacts/result.json"}, Timeout: 10 * time.Second})
			if err != nil || artifact.ExitCode != 0 || artifact.Truncated || domain.ArtifactDigest([]byte(artifact.Stdout)) != task.ArtifactHash {
				t.Fatalf("artifact readback mismatch: %v", err)
			}
			t.Log("artifact_verified=true")
			evidence, _ := json.Marshal(map[string]any{"task": task, "metrics": metrics})
			t.Logf("wl_mix=%s", evidence)
			cell.NeighborProfile = "cpu"
			cell.NeighborParameters = map[string]float64{"workers": 1}
			id, state, _, err := g.StartNeighborWithState(ctx, h, cell)
			if err != nil || id == "" || state != "running" {
				t.Fatalf("start: %q %q %v", id, state, err)
			}
			defer func() {
				if id != "" {
					_ = g.StopNeighbor(ctx, h, id)
				}
			}()
			time.Sleep(time.Second)
			state, metrics, err = g.NeighborStatus(ctx, h, id)
			pressure := false
			for _, sample := range metrics {
				if sample.MetricName == "neighbor.cpu_duty_cycle" && sample.Quality == domain.QualityMeasured && sample.Value != nil && *sample.Value > 0 {
					pressure = true
				}
			}
			if err != nil || state != "running" || !pressure {
				t.Fatalf("neighbor: %s %v %v", state, metrics, err)
			}
			if err = g.StopNeighbor(ctx, h, id); err != nil {
				t.Fatal(err)
			}
			if state, _, err = g.NeighborStatus(ctx, h, id); err != nil || state != "stopped" {
				t.Fatalf("stop: %s %v", state, err)
			}
			id = ""
			t.Log("cross_command_neighbor_running=true measured_cpu_duty=true after_stop=stopped")
		},
	})
}
