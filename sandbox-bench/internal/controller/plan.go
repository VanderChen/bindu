package controller

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"sandbox-bench/internal/domain"
)

// VerifyPlan fails closed on a truncated, duplicated or mixed batch. A
// planned-but-unstarted task must have an explicit failure row, not disappear.
func VerifyPlan(dir string, tasks []domain.TaskResult) error {
	data, err := os.ReadFile(filepath.Join(dir, "planned_tasks.json"))
	if errors.Is(err, os.ErrNotExist) {
		for _, t := range tasks {
			if t.ClosedLoop {
				return errors.New("closed-loop plan missing")
			}
		}
		return nil // original open-loop files
	}
	if err != nil {
		return err
	}
	var plan []plannedTask
	if err = json.Unmarshal(data, &plan); err != nil {
		return err
	}
	if len(plan) == 0 || len(plan) != len(tasks) {
		return fmt.Errorf("incomplete plan: %d planned, %d result rows", len(plan), len(tasks))
	}
	remaining := make(map[string]plannedTask, len(plan))
	for _, item := range plan {
		if _, exists := remaining[item.TaskID]; exists || item.TaskID == "" || item.RunID != plan[0].RunID || item.Density < 1 || item.Worker < 0 || item.Worker >= item.Density {
			return fmt.Errorf("invalid or duplicate planned task %q", item.TaskID)
		}
		remaining[item.TaskID] = item
	}
	type group struct {
		node     string
		verified bool
		window   float64
		d        int
		workers  map[int]string
		ids      map[string]int
	}
	cells := map[string]*group{}
	for _, t := range tasks {
		item, ok := remaining[t.TaskID]
		if !ok || !t.ClosedLoop || item.RunID != t.RunID || item.CellID != t.CellID || item.Round != t.IndependentRun || item.Density != t.ActiveDensity {
			return fmt.Errorf("unexpected or duplicate result %q", t.TaskID)
		}
		delete(remaining, t.TaskID)
		g := cells[t.CellID]
		if g == nil {
			g = &group{t.NodeID, t.DensityVerified, t.WindowMS, t.ActiveDensity, map[int]string{}, map[string]int{}}
			cells[t.CellID] = g
		}
		if g.verified != t.DensityVerified || g.window != t.WindowMS || g.d != t.ActiveDensity || t.Valid && (!t.DensityVerified || !t.Attempted) {
			return fmt.Errorf("inconsistent closed-loop cell %s", t.CellID)
		}
		if !g.verified {
			continue
		}
		if t.NodeID == "" || g.node != t.NodeID || t.SandboxID == "" || t.WindowMS <= 0 {
			return fmt.Errorf("missing placement or scoring window in %s", t.CellID)
		}
		if previous, ok := g.workers[item.Worker]; ok && previous != t.SandboxID {
			return fmt.Errorf("worker changed sandbox in %s", t.CellID)
		}
		if previous, ok := g.ids[t.SandboxID]; ok && previous != item.Worker {
			return fmt.Errorf("duplicate sandbox in %s", t.CellID)
		}
		g.workers[item.Worker] = t.SandboxID
		g.ids[t.SandboxID] = item.Worker
	}
	for key, g := range cells {
		if g.verified && len(g.ids) != g.d {
			return fmt.Errorf("wrong active density for %s", key)
		}
	}
	return nil
}
