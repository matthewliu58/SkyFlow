package routing

import (
	"io"
	"log/slog"
	"math"
	"sync"
	"testing"

	"control-plane/storage"
)

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func buildTel(ip string, links map[string]float64) *storage.NetworkTelemetry {
	tel := &storage.NetworkTelemetry{
		PublicIP:        ip,
		Provider:        "gcp",
		Continent:       "EU",
		NodeCongestion:  storage.NodeCongestionInfo{AvgWeightedCache: 0.1},
		LinksCongestion: map[string]storage.LinkCongestionInfo{},
	}
	for target, loss := range links {
		tel.LinksCongestion[target] = storage.LinkCongestionInfo{TargetIP: target, PacketLoss: loss}
	}
	return tel
}

// Regression: RemoveNode must delete edges whose endpoints are the split
// virtual nodes ("ip-1"/"ip-2"); the old bare-IP comparison matched nothing.
func TestRemoveNodeDeletesEdges(t *testing.T) {
	g := NewGraphManager(testLogger())
	g.AddNode(buildTel("10.0.0.1", nil), "t")
	g.AddNode(buildTel("10.0.0.2", nil), "t")

	if len(g.edges) == 0 {
		t.Fatal("expected edges after AddNode")
	}
	g.RemoveNode("10.0.0.1", "t")

	for key, e := range g.edges {
		for _, end := range []string{e.SourceIp, e.DestinationIp} {
			if end == "10.0.0.1" || end == InNode("10.0.0.1") || end == OutNode("10.0.0.1") {
				t.Fatalf("stale edge %s still references removed node", key)
			}
		}
	}
	// The surviving node keeps its own virtual edge.
	if _, ok := g.edges[InNode("10.0.0.2")+"->"+OutNode("10.0.0.2")]; !ok {
		t.Fatal("surviving node's virtual edge was deleted")
	}
	if _, ok := g.nodes["10.0.0.1"]; ok {
		t.Fatal("node not removed")
	}
}

// Regression: the reverse edge (other->new) must use the OTHER node's loss
// toward us, not our loss toward it.
func TestReverseEdgeUsesOtherNodeLoss(t *testing.T) {
	g := NewGraphManager(testLogger())
	// A measured 50% loss toward B; B measured nothing toward A.
	g.AddNode(buildTel("10.0.0.1", map[string]float64{"10.0.0.2": 0.5}), "t")
	g.AddNode(buildTel("10.0.0.2", nil), "t")

	forward := g.edges[OutNode("10.0.0.1")+"->"+InNode("10.0.0.2")] // A->B, loss 0.5
	reverse := g.edges[OutNode("10.0.0.2")+"->"+InNode("10.0.0.1")] // B->A, loss 0
	if forward == nil || reverse == nil {
		t.Fatal("inter-node edges missing")
	}
	if forward.Weight() <= 0 {
		t.Fatalf("A->B weight = %v, want > 0 (loss 0.5)", forward.Weight())
	}
	if reverse.Weight() != 0 {
		t.Fatalf("B->A weight = %v, want 0 (no loss measured); forward leak?", reverse.Weight())
	}
}

// Regression: AddNode (etcd watch goroutine) and Dijkstra (HTTP handler)
// run concurrently; edge weights must be accessed under lock. Run with -race.
func TestConcurrentAddNodeAndDijkstra(t *testing.T) {
	g := NewGraphManager(testLogger())
	g.AddNode(buildTel("10.0.0.1", map[string]float64{"10.0.0.2": 0.1}), "t")
	g.AddNode(buildTel("10.0.0.2", map[string]float64{"10.0.0.1": 0.1}), "t")

	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			g.AddNode(buildTel("10.0.0.1", map[string]float64{"10.0.0.2": float64(i%10) / 100}), "t")
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			g.AddNode(buildTel("10.0.0.2", map[string]float64{"10.0.0.1": float64(i%10) / 100}), "t")
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			g.Dijkstra(InNode("10.0.0.1"), OutNode("10.0.0.2"))
		}
	}()
	wg.Wait()
}

func TestDijkstraPicksCheapestPath(t *testing.T) {
	g := NewGraphManager(testLogger())
	// Diamond: s->a->t costs 2, s->b->t costs 6 (weights scaled by alpha=1.2).
	g.edges["s->a"] = &Edge{SourceIp: "s", DestinationIp: "a", EdgeWeight: 1}
	g.edges["a->t"] = &Edge{SourceIp: "a", DestinationIp: "t", EdgeWeight: 1}
	g.edges["s->b"] = &Edge{SourceIp: "s", DestinationIp: "b", EdgeWeight: 5}
	g.edges["b->t"] = &Edge{SourceIp: "b", DestinationIp: "t", EdgeWeight: 1}

	path, cost := g.Dijkstra("s", "t")
	want := []string{"s", "a", "t"}
	if len(path) != len(want) {
		t.Fatalf("path = %v, want %v", path, want)
	}
	for i := range want {
		if path[i] != want[i] {
			t.Fatalf("path = %v, want %v", path, want)
		}
	}
	if math.Abs(cost-2.4) > 1e-9 {
		t.Fatalf("cost = %v, want 2.4", cost)
	}

	if p, c := g.Dijkstra("s", "missing"); p != nil || !math.IsInf(c, 1) {
		t.Fatalf("unreachable: path = %v, cost = %v", p, c)
	}
}
