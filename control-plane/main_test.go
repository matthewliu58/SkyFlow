package main

import (
	"control-plane/routing"
	"control-plane/storage"
	"io"
	"log/slog"
	"testing"
)

func watchLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// Regression: etcd DELETE events carry an empty Kv.Value. The handler used to
// call RemoveNode("") and delete nothing, so dead nodes stayed in the graph
// forever. With no value it must fall back to parsing the IP from the key.
func TestHandleRoutingWatchEventDeleteWithoutValue(t *testing.T) {
	g := routing.NewGraphManager(watchLogger())
	g.AddNode(&storage.NetworkTelemetry{PublicIP: "1.2.3.4", Provider: "gcp", Continent: "EU"}, "t")

	HandleRoutingWatchEvent(g, "DELETE", "/routing/1.2.3.4", "", watchLogger())

	if _, ok := g.GetNode("1.2.3.4"); ok {
		t.Fatal("node still present after DELETE with empty value")
	}
	if edges := g.GetEdges(); len(edges) != 0 {
		t.Fatalf("edges = %v, want all removed with the node", edges)
	}
}

// DELETE with the previous value present (WithPrevKV path) must also work.
func TestHandleRoutingWatchEventDeleteWithPrevValue(t *testing.T) {
	g := routing.NewGraphManager(watchLogger())
	g.AddNode(&storage.NetworkTelemetry{PublicIP: "1.2.3.4", Provider: "gcp", Continent: "EU"}, "t")

	val := `{"public_ip":"1.2.3.4","provider":"gcp","continent":"EU"}`
	HandleRoutingWatchEvent(g, "DELETE", "/routing/1.2.3.4", val, watchLogger())

	if _, ok := g.GetNode("1.2.3.4"); ok {
		t.Fatal("node still present after DELETE with prev value")
	}
}

func TestHandleRoutingWatchEventCreate(t *testing.T) {
	g := routing.NewGraphManager(watchLogger())
	val := `{"public_ip":"5.6.7.8","provider":"gcp","continent":"EU","node_congestion":{"avg_weighted_cache":0.1}}`
	HandleRoutingWatchEvent(g, "CREATE", "/routing/5.6.7.8", val, watchLogger())

	node, ok := g.GetNode("5.6.7.8")
	if !ok {
		t.Fatal("node missing after CREATE")
	}
	if node.NodeCongestion.AvgWeightedCache != 0.1 {
		t.Fatalf("AvgWeightedCache = %v, want 0.1", node.NodeCongestion.AvgWeightedCache)
	}
}
