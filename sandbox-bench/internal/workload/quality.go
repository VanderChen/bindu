package workload

import (
	"encoding/hex"
	"errors"
	"fmt"

	"sandbox-bench/internal/domain"
)

// VerifyMixV2 checks the amount of work returned by the guest independently of
// its success flag. The duration band is a separate calibration warning.
func VerifyMixV2(task domain.TaskResult, metrics []domain.MetricSample, cache string) error {
	spec, err := BuiltinVersion("WL-MIX", VersionV2)
	if err != nil {
		return err
	}
	spec.CacheState = cache
	hash, err := hex.DecodeString(task.ArtifactHash)
	if !task.Valid || !task.Success || !task.QualityPass || task.TELMS <= 0 || task.WorkloadID != spec.ID ||
		task.WorkloadVersion != string(spec.Version) || task.InputHash != calculateInputHash(spec) || err != nil || len(hash) != 32 {
		return errors.New("invalid WL-MIX v2 status, workload identity or digest")
	}
	counts := map[string]float64{
		"workload.cpu_operations":         float64(spec.CPUIterations),
		"workload.memory_bytes_accessed":  float64(spec.WorkingSetBytes) * float64(spec.MemorySequentialPasses+spec.MemoryRandomPasses),
		"workload.metadata_operations":    float64(5 * spec.FileCount * spec.MetadataCycles),
		"workload.data_bytes_written":     float64(spec.DataBytes),
		"workload.data_bytes_read":        float64(spec.DataBytes + spec.DataRandomReadBytes),
		"workload.data_random_bytes_read": float64(spec.DataRandomReadBytes),
		"workload.fsync_calls":            float64(spec.PersistenceBytes / 4096),
		"workload.fsync_failures":         0,
	}
	phases := map[string]bool{}
	seen := map[string]bool{}
	for _, m := range metrics {
		if m.Source != "guest.workload" || m.Quality != domain.QualityMeasured || m.Value == nil {
			continue
		}
		if m.MetricName == "workload.phase_duration_ms" {
			phase := m.Labels["phase"]
			if *m.Value <= 0 || m.Labels["workload_version"] != "v2" || phases[phase] {
				return fmt.Errorf("invalid WL-MIX phase %q", phase)
			}
			phases[phase] = true
		}
		if expected, ok := counts[m.MetricName]; ok {
			if seen[m.MetricName] || *m.Value != expected {
				return fmt.Errorf("invalid %s: got %v, want %v", m.MetricName, *m.Value, expected)
			}
			seen[m.MetricName] = true
		}
	}
	for _, phase := range spec.Phases {
		if !phases[phase] {
			return fmt.Errorf("missing WL-MIX phase %s", phase)
		}
	}
	for key := range counts {
		if !seen[key] {
			return fmt.Errorf("missing WL-MIX counter %s", key)
		}
	}
	return nil
}
