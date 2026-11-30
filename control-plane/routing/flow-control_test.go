package routing

import (
	"math"
	"testing"
)

// Regression: a zero/negative path cost means the path is perfectly healthy;
// the old code returned rate 0, starving the client on the BEST paths.
func TestComputeAdmissionRateHealthyPath(t *testing.T) {
	task := Task{WeightU: 1, MinRate: 10, MaxRate: 20}
	for _, cost := range []float64{0, -1} {
		rate := ComputeAdmissionRate(task, cost, 1.0, 100, "t", testLogger())
		if rate != task.MaxRate {
			t.Fatalf("cost=%v: rate = %v, want MaxRate %v", cost, rate, task.MaxRate)
		}
	}
}

func TestComputeAdmissionRateClamping(t *testing.T) {
	task := Task{WeightU: 1, MinRate: 10, MaxRate: 20}

	// Expensive path: rawRate = 100/100 = 1 -> clamp up to MinRate.
	if rate := ComputeAdmissionRate(task, 100, 1.0, 100, "t", testLogger()); rate != 10 {
		t.Fatalf("expensive path rate = %v, want 10", rate)
	}
	// Cheap path: rawRate = 100/1 = 100 -> clamp down to MaxRate.
	if rate := ComputeAdmissionRate(task, 1, 1.0, 100, "t", testLogger()); rate != 20 {
		t.Fatalf("cheap path rate = %v, want 20", rate)
	}
	// Middle: rawRate = 100/8 = 12.5 -> inside [10,20], returned as is.
	if rate := ComputeAdmissionRate(task, 8, 1.0, 100, "t", testLogger()); math.Abs(rate-12.5) > 1e-9 {
		t.Fatalf("mid path rate = %v, want 12.5", rate)
	}
}

func TestComputeAdmissionRatePriority(t *testing.T) {
	// Higher task weight admits a higher rate on the same path.
	low := ComputeAdmissionRate(Task{WeightU: 1, MinRate: 1, MaxRate: 1000}, 8, 1.0, 100, "t", testLogger())
	high := ComputeAdmissionRate(Task{WeightU: 4, MinRate: 1, MaxRate: 1000}, 8, 1.0, 100, "t", testLogger())
	if !(high > low) {
		t.Fatalf("priority not honored: low=%v high=%v", low, high)
	}
}
