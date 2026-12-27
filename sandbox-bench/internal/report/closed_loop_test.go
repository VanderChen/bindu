package report

import (
	"sandbox-bench/internal/domain"
	"testing"
)

func TestClosedDenominatorAndGoodput(t *testing.T) {
	task := domain.TaskResult{ClosedLoop: true, Attempted: true, DensityVerified: true, WindowMS: 2000, Role: domain.RoleMeasuredWorker, ExperimentType: "density", NodeID: "cpu", ActiveDensity: 1, Success: true, Valid: true, QualityPass: true, SLOPass: true, AE2ELMS: 20, TELMS: 17, SLOMS: 100, SuccessRateMin: .5}
	missing := task
	missing.Success, missing.Valid, missing.SLOPass, missing.Attempted = false, false, false, false
	points := DensityChartData([]domain.TaskResult{task, missing})
	p := points[0]
	if p.Planned != 2 || p.Submitted != 1 || p.N != 1 || p.SuccessRate != .5 || p.Goodput == nil || *p.Goodput != .5 || *p.P95 != 20 || *p.TELP95 != 17 || !densitySLO(points)[0].Available {
		t.Fatalf("%+v", p)
	}
	missing.DensityVerified = false
	missing.WindowMS = 0
	points = DensityChartData([]domain.TaskResult{task, missing})
	if densitySLO(points)[0].Available || points[0].Goodput != nil {
		t.Fatal("unverified round counted as stable")
	}
}
