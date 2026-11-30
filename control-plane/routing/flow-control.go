package routing

import (
	"log/slog"
	"math"
)

//α = 1.0 // proportional fairness
//V^M = 100.0      // Control queue size ~ O(100)
//w_k^U    = {1,2,4} // Task priority (SLA)
//w_e^M = 1.0 // Default equal weight for all edges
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
