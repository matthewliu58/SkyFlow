package storage

import (
	"control-plane/model"
	"math"
	"testing"
)

// Regression: node congestion must be the connection-weighted StallRatio
// ([0,1] backpressure fraction), NOT a byte quantity like process RSS.
// Feeding bytes blinded the routing edge weights and the scaling FSM,
// which consume these values as ratio signals.
func TestAggregateReportsUsesStallRatio(t *testing.T) {
	reports := []*model.VMReport{
		{VMID: "a", Queue: model.QueueInfo{ActiveConnections: 3, StallRatio: 0.9}},
		{VMID: "b", Queue: model.QueueInfo{ActiveConnections: 1, StallRatio: 0.1}},
	}
	cong, _ := aggregateReports(reports)

	want := (3*0.9 + 1*0.1) / 4 // 0.7
	if math.Abs(cong.AvgWeightedCache-want) > 1e-9 {
		t.Fatalf("AvgWeightedCache = %v, want %v", cong.AvgWeightedCache, want)
	}
	if cong.AvgWeightedCache > 1 {
		t.Fatalf("AvgWeightedCache = %v leaked byte values into a [0,1] ratio", cong.AvgWeightedCache)
	}
	if cong.TotalActiveConn != 4 {
		t.Fatalf("TotalActiveConn = %v, want 4", cong.TotalActiveConn)
	}
	if cong.VMCount != 2 {
		t.Fatalf("VMCount = %d, want 2", cong.VMCount)
	}
}

func TestAggregateReportsIdleNode(t *testing.T) {
	cong, links := aggregateReports(nil)
	if cong.AvgWeightedCache != 0 || cong.TotalWeightedCache != 0 || cong.VMCount != 0 {
		t.Fatalf("idle aggregation = %+v, want zeros", cong)
	}
	if len(links) != 0 {
		t.Fatalf("idle links = %v, want empty", links)
	}

	// Active connections zero but reports present: still no division by zero.
	cong, _ = aggregateReports([]*model.VMReport{
		{VMID: "a", Queue: model.QueueInfo{ActiveConnections: 0, StallRatio: 0.5}},
	})
	if cong.AvgWeightedCache != 0 {
		t.Fatalf("AvgWeightedCache = %v, want 0 when no active connections", cong.AvgWeightedCache)
	}
}

func TestAggregateReportsLinkAveraging(t *testing.T) {
	reports := []*model.VMReport{
		{VMID: "a", Link: []model.LinkInfo{
			{TargetIP: "10.0.0.2", PacketLoss: 0.2, AverageLatency: 10},
		}},
		{VMID: "b", Link: []model.LinkInfo{
			{TargetIP: "10.0.0.2", PacketLoss: 0.4, AverageLatency: 30},
			{TargetIP: "10.0.0.3", PacketLoss: 0, AverageLatency: 5},
		}},
	}
	_, links := aggregateReports(reports)

	l2, ok := links["10.0.0.2"]
	if !ok {
		t.Fatal("missing link to 10.0.0.2")
	}
	if math.Abs(l2.PacketLoss-0.3) > 1e-9 {
		t.Fatalf("PacketLoss = %v, want 0.3 (average of 0.2 and 0.4)", l2.PacketLoss)
	}
	if math.Abs(l2.AverageLatency-20) > 1e-9 {
		t.Fatalf("AverageLatency = %v, want 20", l2.AverageLatency)
	}
	l3, ok := links["10.0.0.3"]
	if !ok || l3.PacketLoss != 0 || l3.AverageLatency != 5 {
		t.Fatalf("link to 10.0.0.3 = %+v, want loss 0 latency 5", l3)
	}
}
