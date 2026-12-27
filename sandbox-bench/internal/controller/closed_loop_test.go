package controller

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"sandbox-bench/internal/config"
	"sandbox-bench/internal/domain"
	"sandbox-bench/internal/platform"
	"sandbox-bench/internal/platform/fake"
)

func closedConfig() *config.Experiment {
	cfg := experimentConfig()
	cfg.Execution.Arrival = "closed_loop"
	cfg.Execution.RoundTimeoutSeconds = 5
	cfg.Execution.WarmupTasks = 1
	cfg.Matrix.VCPUCounts = []int{2}
	cfg.Matrix.ActiveDensities = []int{2}
	return cfg
}

type placementFake struct {
	*fake.Platform
	other bool
}

func (p *placementFake) Inventory(ctx context.Context, h platform.SandboxHandle) (platform.SandboxInventory, error) {
	inv, err := p.Platform.Inventory(ctx, h)
	if p.other && h.SandboxID == "sandbox-0002" {
		inv.NodeID = "different"
	}
	return inv, err
}
func TestClosedPlanBarrierAndClocks(t *testing.T) {
	cfg := closedConfig()
	p := fake.New(fake.Config{Capabilities: fake.FullCapabilities()})
	dir := t.TempDir()
	var mu sync.Mutex
	var ready, peak, active int
	executing := map[string]bool{}
	both := make(chan struct{})
	g := &scriptedGuest{run: func(ctx context.Context, h platform.SandboxHandle, c Cell, id string) domain.TaskResult {
		if _, err := os.Stat(filepath.Join(dir, "planned_tasks.json")); err != nil {
			t.Error(err)
		}
		if strings.Contains(id, "warmup") {
			if h.SandboxID == "sandbox-0002" {
				time.Sleep(20 * time.Millisecond)
			}
			mu.Lock()
			ready++
			mu.Unlock()
		} else {
			mu.Lock()
			if ready != 2 || executing[h.SandboxID] {
				t.Error("missing barrier or per-sandbox overlap")
			}
			executing[h.SandboxID] = true
			active++
			if active > peak {
				peak = active
				if peak == 2 {
					close(both)
				}
			}
			mu.Unlock()
			select {
			case <-both:
			case <-ctx.Done():
				t.Error("no inter-worker concurrency")
			}
			time.Sleep(time.Millisecond)
			if p.ResourceCount() != 2 {
				t.Error("early delete")
			}
			mu.Lock()
			active--
			executing[h.SandboxID] = false
			mu.Unlock()
		}
		return domain.TaskResult{TaskID: id, GuestVCPUCount: c.VCPUCount, WorkloadID: c.Workload.ID, WorkloadVersion: string(c.Workload.Version), Success: true, QualityPass: true, Valid: true, AE2ELMS: 9999, TELMS: 111}
	}}
	r := NewRunner(p, g)
	result, err := r.Run(context.Background(), cfg, []string{"EXP-DENSITY"}, dir)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "planned_tasks.json"))
	var plan []plannedTask
	if err != nil || json.Unmarshal(raw, &plan) != nil || len(plan) != 6 || len(result.Results) != 6 || peak != 2 || p.ResourceCount() != 0 {
		t.Fatal("incorrect planned or physical counts")
	}
	for i, task := range result.Results {
		if !task.DensityVerified || !task.Attempted || task.TaskID != plan[i].TaskID || task.NodeID != "fake-node" || task.TELMS != 111 || task.ClientLatencyMS <= 0 || task.ClientLatencyMS != task.AE2ELMS || task.AE2ELMS == 9999 || task.WindowMS < task.EndOffsetMS || !task.SLOPass {
			t.Fatalf("%+v", task)
		}
	}
	if err := VerifyPlan(dir, result.Results); err != nil {
		t.Fatal(err)
	}
	if VerifyPlan(dir, result.Results[:5]) == nil {
		t.Fatal("accepted partial results")
	}
	for _, mutate := range []func([]domain.TaskResult){
		func(tasks []domain.TaskResult) { tasks[1] = tasks[0] },
		func(tasks []domain.TaskResult) { tasks[1].NodeID = "other" },
		func(tasks []domain.TaskResult) { tasks[3].SandboxID = tasks[0].SandboxID },
		func(tasks []domain.TaskResult) { tasks[4].ActiveDensity = 1 },
	} {
		copyRows := append([]domain.TaskResult(nil), result.Results...)
		mutate(copyRows)
		if VerifyPlan(dir, copyRows) == nil {
			t.Fatalf("accepted inconsistent results")
		}
	}
	if _, err := NewRunner(p, g).Run(context.Background(), cfg, []string{"EXP-DENSITY"}, dir); err == nil {
		t.Fatal("overwrote a prior run")
	}
}
func TestClosedSetupFailuresKeepDenominatorAndClean(t *testing.T) {
	for _, tc := range []struct {
		op    string
		other bool
	}{
		{"create", false}, {"probe", false}, {"info", false}, {"", true}, {"delete", false},
	} {
		t.Run("fail_"+tc.op, func(t *testing.T) {
			failures := map[string]platform.ErrorClass{}
			if tc.op != "" {
				failures[tc.op] = platform.ErrPlatformError
			}
			p := &placementFake{fake.New(fake.Config{Capabilities: fake.FullCapabilities(), Failures: failures}), tc.other}
			g := &scriptedGuest{run: func(_ context.Context, _ platform.SandboxHandle, c Cell, id string) domain.TaskResult {
				if tc.op != "delete" {
					t.Error("scored without setup")
				}
				return domain.TaskResult{TaskID: id, GuestVCPUCount: c.VCPUCount, WorkloadID: c.Workload.ID, WorkloadVersion: string(c.Workload.Version), Success: true, QualityPass: true, Valid: true}
			}}
			result, err := NewRunner(p, g).Run(context.Background(), closedConfig(), []string{"EXP-DENSITY"}, t.TempDir())
			if err == nil || len(result.Results) != 6 || p.ResourceCount() != 0 {
				t.Fatalf("got %d tasks, resources=%d err=%v", len(result.Results), p.ResourceCount(), err)
			}
			for _, task := range result.Results {
				if task.Valid || task.FailureStage == "" || task.DensityVerified || task.SLOPass {
					t.Fatalf("incorrect success %+v", task)
				}
			}
		})
	}
}

type uncertainGuest struct{ *scriptedGuest }

func (uncertainGuest) RunWorkload(context.Context, platform.SandboxHandle, Cell, string) (domain.TaskResult, []domain.MetricSample, error) {
	return domain.TaskResult{}, nil, errors.New("lost exec response")
}
func TestClosedUnknownOutcomeDoesNotRetry(t *testing.T) {
	cfg := closedConfig()
	cfg.Execution.WarmupTasks = 0
	p := fake.New(fake.Config{Capabilities: fake.FullCapabilities()})
	result, err := NewRunner(p, uncertainGuest{}).Run(context.Background(), cfg, []string{"EXP-DENSITY"}, t.TempDir())
	if err == nil || len(result.Results) != 6 || p.ResourceCount() != 0 {
		t.Fatal(err)
	}
	for i, task := range result.Results {
		if task.Attempted != (i%3 == 0) || task.Valid {
			t.Fatalf("uncertain command replay: %+v", task)
		}
	}
}

func TestClosedFailedCleanupStopsNextRound(t *testing.T) {
	cfg := closedConfig()
	cfg.Execution.IndependentRuns = 2
	cfg.Execution.WarmupTasks = 0
	p := fake.New(fake.Config{Capabilities: fake.FullCapabilities(), Failures: map[string]platform.ErrorClass{"delete": platform.ErrCleanupFailed}})
	result, err := NewRunner(p, uncertainGuest{}).Run(context.Background(), cfg, []string{"EXP-DENSITY"}, t.TempDir())
	if err == nil || len(result.Results) != 12 || p.ResourceCount() != 0 {
		t.Fatal(err)
	}
	creates := 0
	for _, op := range p.Operations() {
		if op.Name == "create" {
			creates++
		}
	}
	if creates != 2 {
		t.Fatalf("created %d sandboxes after cleanup errors", creates)
	}
	for _, row := range result.Results[6:] {
		if row.Attempted || row.Valid || row.FailureStage != "not_started" {
			t.Fatal(row)
		}
	}
}
