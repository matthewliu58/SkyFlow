package routing

import (
	"log/slog"
	"math"
)

// DQC control weights (paper Sec. 4.2, Eq. 4):
//
//	W_e(t) = w^R_e · Q_e(t) + V^R · p_e
//
// Virtual edges (proxy processing/buffering): Q_e >= 0, p_e = 0.
// Physical edges (inter-cloud links):       Q_e ~= 0, p_e > 0.
// Rate allocation uses the α-fair closed form (V^R·w^U_k / Σ_path W_e)^(1/α).
const (
	// VR is V^R: the utility–congestion–cost trade-off knob. Larger values
	// push utility closer to optimal at the cost of larger queues (O(V^R)).
	VR = 100.0
	// WR is the default w^R_e: congestion weight on virtual-edge backlog.
	// Q_e is the reported stall ratio in [0,1]; WR scales it to be comparable
	// with V^R·p_e for typical cross-cloud prices (~0.01–0.15 $/GB).
	WR = 10.0
	// WLossAux weights observed packet loss as an AUXILIARY physical-edge
	// avoidance signal (paper Sec. 8.1.1). It is outside the drift-plus-penalty
	// queue dynamics and does not affect the stability guarantees.
	WLossAux = 5.0
)

//α = 1.0 // proportional fairness
//w_k^U    = {1,2,4} // Task priority (SLA)
//a_k_max = Link bottleneck // Mbps or packets/s

type Task struct {
	ID      string
	WeightU float64 // w_k^U
	MinRate float64
	MaxRate float64 // a_k^max
}

func ComputeAdmissionRate(
	task Task,
	cost float64,
	alpha float64,
	V float64,
	pre string,
	logger *slog.Logger,
) float64 {

	logger.Info("ComputeAdmissionRate", slog.String("pre", pre),
		slog.Any("task", task), slog.Any("cost", cost),
		slog.Any("alpha", alpha), slog.Any("V", V))

	// compute path cost C_k^*(t)
	var pathCost float64 = cost

	// numerical safety: a zero/negative cost means the path is perfectly
	// healthy; admit at the maximum rate instead of starving the client
	// with rate 0 (the old behavior penalized the best paths).
	if pathCost <= 0 {
		return task.MaxRate
	}

	// closed-form optimal rate
	rawRate := math.Pow(
		V*task.WeightU/pathCost,
		1.0/alpha,
	)

	logger.Info("ComputeAdmissionRate", slog.String("pre", pre), slog.Any("rawRate", rawRate))

	// projection to a feasible region
	if rawRate < task.MinRate {
		return task.MinRate
	}
	if rawRate > task.MaxRate {
		return task.MaxRate
	}

	return rawRate
}
