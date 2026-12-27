package controller

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"sandbox-bench/internal/config"
	"sandbox-bench/internal/domain"
	"sandbox-bench/internal/platform"
	"sandbox-bench/internal/workload"
)

type plannedTask struct {
	RunID     string `json:"run_id"`
	CellID    string `json:"cell_id"`
	RequestID string `json:"request_id"`
	TaskID    string `json:"task_id"`
	Density   int    `json:"density"`
	Round     int    `json:"round"`
	Worker    int    `json:"worker"`
}

func (r *Runner) initClosedRun(cfg *config.Experiment, kinds []string) error {
	for _, kind := range kinds {
		if kind != "EXP-DENSITY" && kind != "EXP-CORE" {
			return fmt.Errorf("closed_loop: unsupported experiment %q", kind)
		}
	}
	if cfg.Execution.RoundTimeoutSeconds <= 0 || cfg.Execution.TimeoutSeconds <= 0 || cfg.Execution.TasksPerCell <= 0 {
		return errors.New("closed_loop requires task count, command and round budgets")
	}
	if r.RunID == "" {
		var nonce [8]byte
		if _, err := rand.Read(nonce[:]); err != nil {
			return err
		}
		name := strings.Map(func(ch rune) rune {
			if ch >= '0' && ch <= '9' || ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch == '-' {
				return ch
			}
			return '_'
		}, cfg.ExperimentID)
		r.RunID = fmt.Sprintf("%s-%s-%x", r.provider.Name(), name, nonce)
	}
	return nil
}

func (r *Runner) requestID(c Cell, w int) string {
	return fmt.Sprintf("%s/%s/d%d/%s/%d", r.RunID, c.ID, c.ActiveDensity, c.Role, w)
}
func (r *Runner) scoreID(c Cell, w, n int) string {
	return r.RunID + "-" + workerTaskID(c, w, fmt.Sprintf("task-%04d", n))
}

func (r *Runner) writePlan(dir string, cfg *config.Experiment, cells []Cell) error {
	var plan []plannedTask
	for _, c := range cells {
		for w := 0; w < c.ActiveDensity; w++ {
			for n := 0; n < cfg.Execution.TasksPerCell; n++ {
				plan = append(plan, plannedTask{r.RunID, c.ID, r.requestID(c, w), r.scoreID(c, w, n), c.ActiveDensity, c.IndependentRun, w})
			}
		}
	}
	f, err := os.OpenFile(filepath.Join(dir, "planned_tasks.json"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}
	return errors.Join(json.NewEncoder(f).Encode(plan), f.Sync(), f.Close())
}

type closedWorker struct {
	handle       platform.SandboxHandle
	info         platform.SandboxInfo
	entry        domain.SandboxManifestEntry
	tasks        []domain.TaskResult
	metrics      []domain.MetricSample
	err, cleanup error
}

func (w *closedWorker) fail(stage string, err error) {
	if w.err == nil {
		w.entry.FailureStage, w.err = stage, err
	}
}

// Each phase joins all workers. No sandbox can start scoring before the last
// warmup, or be deleted while another worker is still measuring.
func parallelWorkers(workers []closedWorker, f func(int, *closedWorker)) {
	var wg sync.WaitGroup
	wg.Add(len(workers))
	for i := range workers {
		go func(i int) { defer wg.Done(); f(i, &workers[i]) }(i)
	}
	wg.Wait()
}

func sameNode(workers []closedWorker) bool {
	seen := map[string]bool{}
	for i := range workers {
		w := &workers[i]
		if w.err != nil {
			return false
		}
		id := w.handle.SandboxID
		if id == "" || seen[id] || w.entry.NodeID == "" || w.entry.NodeID != workers[0].entry.NodeID {
			w.fail("placement", errors.New("duplicate sandbox or unverified common node"))
			return false
		}
		seen[id] = true
	}
	return len(workers) > 0
}

func (r *Runner) verifyWorker(ctx context.Context, w *closedWorker) {
	inv, err := r.provider.Inventory(ctx, w.handle)
	if err == nil && (!inv.Trusted || inv.SandboxID != w.handle.SandboxID || inv.NodeID == "" || (w.entry.NodeID != "" && inv.NodeID != w.entry.NodeID)) {
		err = errors.New("missing or changed node evidence")
	}
	if err == nil && w.entry.NodeID != "" && (w.entry.CgroupPath != inv.CgroupPath || !slices.Equal(w.entry.VMMPIDs, inv.PID)) {
		err = errors.New("sandbox process or cgroup changed during measurement")
	}
	if err != nil {
		w.fail("placement", platform.NewError(platform.ErrPlacementVerificationFailed, "verify", r.provider.Name(), err))
		return
	}
	w.entry.NodeID, w.entry.VMMPIDs, w.entry.CgroupPath = inv.NodeID, inv.PID, inv.CgroupPath
	w.entry.PlacementDomainID = inv.PlacementDomainID
}

func (r *Runner) prepareClosed(ctx context.Context, cfg *config.Experiment, c Cell, i int, w *closedWorker) {
	id := r.requestID(c, i)
	w.entry = domain.SandboxManifestEntry{RequestID: id, CellID: c.ID, VCPUCount: c.VCPUCount, MemoryMiB: cfg.Guest.MemoryMiB, StorageMode: cfg.Storage.Mode, Role: c.Role}
	if err := r.validateNUMACapability(c); err != nil {
		w.fail("admission", err)
		return
	}
	input, err := workload.BuiltinVersion(c.Workload.ID, c.Workload.Version)
	if err != nil {
		w.fail("admission", err)
		return
	}
	hash := input.InputHash
	if c.Workload.ContentHash != "" {
		hash = c.Workload.ContentHash
	}
	spec := platform.SandboxSpec{Resources: platform.ResourceSpec{VCPUCount: c.VCPUCount, MemoryMiB: cfg.Guest.MemoryMiB}, Role: c.Role,
		Timeout: time.Duration(cfg.Execution.RoundTimeoutSeconds) * time.Second, Placement: platform.PlacementRequest{Mode: c.NUMAMode},
		RequestID: id, IdempotencyKey: id, GuestAgentVersion: cfg.Guest.AgentVersion, ContentHash: hash,
		Labels: map[string]string{"run_id": r.RunID, "cell_id": c.ID, "worker_index": fmt.Sprint(i)}}
	if err = r.provider.Validate(ctx, spec); err != nil {
		w.fail("admission", err)
		return
	}
	start := time.Now()
	w.handle, err = r.provider.Create(ctx, spec)
	w.entry.SandboxID = w.handle.SandboxID
	if err != nil {
		stage := "create"
		if class := platform.ErrorClassOf(err); class == platform.ErrAdmissionDenied || class == platform.ErrResourceExhausted {
			stage = "admission"
		}
		w.fail(stage, err)
		return
	}
	probe, err := r.provider.Probe(ctx, w.handle)
	if err != nil || !probe.Ready || !probe.TTICompleted {
		if err == nil {
			err = errors.New("guest probe incomplete")
		}
		w.fail("probe", err)
		return
	}
	w.entry.TTIMS = milliseconds(time.Since(start))
	w.info, err = r.provider.Info(ctx, w.handle)
	if err != nil || w.info.SandboxID != w.handle.SandboxID || w.info.VCPUCount != c.VCPUCount || w.info.MemoryMiB != cfg.Guest.MemoryMiB ||
		(c.NUMAMode != "platform_default" && (w.info.Verification != platform.VerificationGuestMemoryVerified || w.info.ActualNUMAMode != c.NUMAMode)) {
		if err == nil {
			err = errors.New("incorrect sandbox, shape or NUMA placement")
		}
		w.fail("info", err)
		return
	}
	w.entry.ExecutionID, w.entry.ActualVCPUCount, w.entry.ActualMemoryMiB = w.info.ExecutionID, w.info.VCPUCount, w.info.MemoryMiB
	w.entry.ResourceEvidence = "measured"
	r.verifyWorker(ctx, w)
}

func milliseconds(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

func (r *Runner) closedTask(ctx context.Context, cfg *config.Experiment, c Cell, w *closedWorker, id string, release time.Time) (domain.TaskResult, []domain.MetricSample) {
	cmd, cancel := context.WithTimeout(ctx, time.Duration(cfg.Execution.TimeoutSeconds)*time.Second)
	defer cancel()
	started := time.Now()
	task, samples, err := r.guest.RunWorkload(cmd, w.handle, c, id)
	end := time.Now()
	if err == nil {
		err = cmd.Err()
	}
	task.SubmitTime, task.AvailableTime = started.UTC(), end.UTC()
	task.ClientLatencyMS = milliseconds(end.Sub(started))
	task.AE2ELMS = task.ClientLatencyMS
	task.Attempted = true
	if !release.IsZero() {
		task.StartOffsetMS = milliseconds(started.Sub(release))
		task.EndOffsetMS = milliseconds(end.Sub(release))
	}
	if err != nil {
		task.Success, task.QualityPass, task.Valid = false, false, false
		task.FailureStage, task.ErrorMessage = "task", err.Error()
		task.Timeout = errors.Is(err, context.DeadlineExceeded) || platform.ErrorClassOf(err) == platform.ErrTimeout
		task.ErrorClass = string(platform.ErrorClassOf(err))
		if task.ErrorClass == "" {
			task.ErrorClass = "execution_failed"
		}
	} else if !task.Success {
		task.Valid = false
		task.FailureStage = "task"
	} else {
		if task.TaskID != id || task.GuestVCPUCount != c.VCPUCount || task.WorkloadID != c.Workload.ID || task.WorkloadVersion != string(c.Workload.Version) {
			task.QualityPass = false
			task.ErrorMessage = "unexpected guest task ID, workload version or vCPU count"
		} else if c.Workload.ID == "WL-MIX" && c.Workload.Version == workload.VersionV2 {
			if err := workload.VerifyMixV2(task, samples, c.Workload.CacheState); err != nil {
				task.QualityPass = false
				task.ErrorMessage = err.Error()
			}
		}
		if !task.QualityPass || !task.Valid {
			task.Valid = false
			task.FailureStage, task.ErrorClass = "quality", "quality_failed"
		}
	}
	for i := range samples {
		samples[i].RunID, samples[i].CellID, samples[i].SandboxID = r.RunID, c.ID, w.handle.SandboxID
		if samples[i].Labels == nil {
			samples[i].Labels = map[string]string{}
		}
		samples[i].Labels["task_id"] = id
	}
	return task, samples
}

func (r *Runner) cleanupClosed(_ int, w *closedWorker) {
	if w.handle.SandboxID == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	err := r.provider.Delete(ctx, w.handle)
	cancel()
	if err != nil {
		ctx, cancel = context.WithTimeout(context.Background(), 30*time.Second)
		forceErr := r.provider.ForceCleanup(ctx, w.handle)
		cancel()
		w.cleanup = errors.Join(err, forceErr)
		w.entry.Cleaned = forceErr == nil
		w.fail("cleanup", w.cleanup)
	} else {
		w.entry.Cleaned = true
	}
}

func (r *Runner) runClosedCell(parent context.Context, cfg *config.Experiment, c Cell) ([]domain.TaskResult, []domain.MetricSample, []domain.SandboxManifestEntry, []error) {
	ctx, cancel := context.WithTimeout(parent, time.Duration(cfg.Execution.RoundTimeoutSeconds)*time.Second)
	defer cancel()
	workers := make([]closedWorker, c.ActiveDensity)
	parallelWorkers(workers, func(i int, w *closedWorker) {
		w.tasks = make([]domain.TaskResult, cfg.Execution.TasksPerCell)
		if err := ctx.Err(); err != nil {
			w.entry.RequestID, w.entry.CellID = r.requestID(c, i), c.ID
			w.fail("not_started", err)
			return
		}
		prep, cancel := context.WithTimeout(ctx, time.Duration(cfg.Execution.TimeoutSeconds)*time.Second)
		defer cancel()
		r.prepareClosed(prep, cfg, c, i, w)
	})
	if sameNode(workers) {
		parallelWorkers(workers, func(i int, w *closedWorker) {
			for n := 0; n < cfg.Execution.WarmupTasks; n++ {
				id := r.RunID + "-" + workerTaskID(c, i, fmt.Sprintf("warmup-%04d", n))
				task, _ := r.closedTask(ctx, cfg, c, w, id, time.Time{})
				if !task.Valid || !task.Success || !task.QualityPass {
					w.fail("warmup", fmt.Errorf("warmup %s: %s %s", id, task.ErrorClass, task.ErrorMessage))
					return
				}
			}
			r.verifyWorker(ctx, w)
			w.entry.Ready = w.err == nil
		})
	}
	window := 0.0
	if sameNode(workers) && ctx.Err() == nil {
		release := time.Now()
		parallelWorkers(workers, func(i int, w *closedWorker) {
			for n := range w.tasks {
				if ctx.Err() != nil {
					w.fail("budget", ctx.Err())
					return
				}
				task, samples := r.closedTask(ctx, cfg, c, w, r.scoreID(c, i, n), release)
				w.tasks[n] = task
				w.metrics = append(w.metrics, samples...)
				// Do not submit over a command whose execution state is uncertain.
				if task.FailureStage == "task" {
					return
				}
			}
		})
		for _, w := range workers {
			for _, task := range w.tasks {
				window = max(window, task.EndOffsetMS)
			}
		}
		parallelWorkers(workers, func(_ int, w *closedWorker) { r.verifyWorker(ctx, w) })
	}
	parallelWorkers(workers, r.cleanupClosed)
	verified := sameNode(workers) && window > 0
	var tasks []domain.TaskResult
	var metrics []domain.MetricSample
	var entries []domain.SandboxManifestEntry
	var cleanup []error
	for i, w := range workers {
		if w.cleanup != nil {
			cleanup = append(cleanup, w.cleanup)
		}
		metrics = append(metrics, w.metrics...)
		entries = append(entries, w.entry)
		for n, t := range w.tasks {
			if !t.Attempted {
				t.FailureStage, t.ErrorClass = "not_started", "not_started"
				if w.err != nil {
					t.FailureStage, t.ErrorMessage = w.entry.FailureStage, w.err.Error()
					t.Timeout = errors.Is(w.err, context.DeadlineExceeded) || platform.ErrorClassOf(w.err) == platform.ErrTimeout
					if class := platform.ErrorClassOf(w.err); class != "" {
						t.ErrorClass = string(class)
					}
				}
			}
			t.Valid = t.Valid && verified && t.Success && t.QualityPass
			t.SLOPass = t.Valid && t.ClientLatencyMS <= c.Workload.SLOMS
			if t.Attempted && !verified && t.FailureStage == "" {
				t.FailureStage = "invalid_round"
			}
			t.ClosedLoop, t.WindowMS, t.DensityVerified = true, window, verified
			t.RunID, t.IndependentRun, t.CellID, t.TaskID = r.RunID, c.IndependentRun, c.ID, r.scoreID(c, i, n)
			t.SandboxID, t.PlatformSandboxID, t.NodeID = w.handle.SandboxID, w.handle.SandboxID, w.entry.NodeID
			t.WarmupRun, t.Role, t.Provider = r.warmup, c.Role, r.provider.Name()
			t.ExperimentType, t.ActiveDensity, t.VCPUCount = c.ExperimentType, c.ActiveDensity, c.VCPUCount
			t.NeighborProfile, t.PressureLevel, t.StorageMode = c.NeighborProfile, c.PressureLevel, cfg.Storage.Mode
			t.NUMAModeRequested, t.NUMAModeActual, t.NUMAVerification = c.NUMAMode, w.info.ActualNUMAMode, string(w.info.Verification)
			t.TemplateID, t.TTIMS = w.info.TemplateID, w.entry.TTIMS
			t.WorkloadID, t.WorkloadVersion = c.Workload.ID, string(c.Workload.Version)
			t.SLOMS, t.SuccessRateMin = c.Workload.SLOMS, c.Workload.SuccessRateMin
			if c.ExperimentType == "density" && r.physicalCores > 0 {
				t.OCR, t.OCRAvailable = float64(c.ActiveDensity*c.VCPUCount)/float64(r.physicalCores), true
			}
			tasks = append(tasks, t)
		}
	}
	return tasks, metrics, entries, cleanup
}
