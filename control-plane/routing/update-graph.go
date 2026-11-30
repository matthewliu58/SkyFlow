package routing

import (
	"control-plane/storage"
	"control-plane/util"
	"fmt"
	"log/slog"
	"sync"
)

type Edge struct {
	SourceIp             string  `json:"source_ip"`             // Node A name/ID
	DestinationIp        string  `json:"destination_ip"`        // Node B name/ID
	SourceProvider       string  `json:"source_provider"`       // Node A cloud provider // Node extra info
	SourceContinent      string  `json:"source_continent"`      // Node A continent
	DestinationProvider  string  `json:"destination_provider"`  // Node B cloud provider
	DestinationContinent string  `json:"destination_continent"` // Node B continent
	EdgeWeight           float64 `json:"edge_weight"`           // Combined weight for shortest path calculation
	//BandwidthPrice float64 `json:"bandwidth_price"` // Node A egress bandwidth price ($/GB)// Network/cache info
	//Latency float64 `json:"latency"` // A->B latency
	//Loss float64 `json:"loss"` //A->B packet loss rate
	//CacheUsageRatio float64 `json:"cache_usage_ratio"` // Cache usage ratio [0,1]
	mu sync.RWMutex // Protect dynamic fields (BandwidthPrice, Latency, CacheUsageRatio, EdgeWeight)
}

func (e *Edge) UpdateWeight(newWeight float64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.EdgeWeight = newWeight
}

func (e *Edge) Weight() float64 {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.EdgeWeight
}

type GraphManager struct {
	mu     sync.RWMutex
	edges  map[string]*Edge                     // key: "source->destination"
	nodes  map[string]*storage.NetworkTelemetry // storage.NetworkTelemetry
	logger *slog.Logger
}

// NewGraphManager initializes a new GraphManager
func NewGraphManager(logger *slog.Logger) *GraphManager {
	return &GraphManager{
		edges:  make(map[string]*Edge),
		nodes:  make(map[string]*storage.NetworkTelemetry),
		logger: logger,
	}
}

func (g *GraphManager) GetNode(id string) (*storage.NetworkTelemetry, bool) {
	g.mu.RLock()
	defer g.mu.RUnlock()

	node, ok := g.nodes[id]
	return node, ok
}

func (g *GraphManager) GetNodes() []*storage.NetworkTelemetry {
	g.mu.RLock()
	defer g.mu.RUnlock()

	nodes := make([]*storage.NetworkTelemetry, 0, len(g.nodes))
	for _, node := range g.nodes {
		nodes = append(nodes, node)
	}

	return nodes
}

func (g *GraphManager) RemoveNode(id, logPre string) {
	g.mu.Lock()
	defer g.mu.Unlock()

	// Delete node
	delete(g.nodes, id)

	// Delete all edges related to this node. Edge endpoints are the split
	// virtual nodes ("ip-1"/"ip-2"), so match all forms; comparing against
	// the bare IP alone never matched and left stale edges behind.
	in, out := InNode(id), OutNode(id)
	for key, e := range g.edges {
		if e.SourceIp == id || e.DestinationIp == id ||
			e.SourceIp == in || e.DestinationIp == in ||
			e.SourceIp == out || e.DestinationIp == out {
			delete(g.edges, key)
		}
	}
}

func (g *GraphManager) GetEdges() []*Edge {
	g.mu.RLock()
	defer g.mu.RUnlock()
	list := make([]*Edge, 0, len(g.edges))
	for _, e := range g.edges {
		list = append(list, e)
	}
	return list
}

func (g *GraphManager) GetEdge(edgeID string) *Edge {
	g.mu.RLock()
	defer g.mu.RUnlock()

	if e, ok := g.edges[edgeID]; ok {
		return e
	}
	return nil
}

func InNode(n string) string {
	return n + "-1"
}

func OutNode(n string) string {
	return n + "-2"
}

func (g *GraphManager) AddNode(node *storage.NetworkTelemetry, logPre string) {
	g.mu.Lock()
	defer g.mu.Unlock()

	// 1. Add node
	g.nodes[node.PublicIP] = node

	// 2. Add virtual edge (in->out)
	in := InNode(node.PublicIP)
	out := OutNode(node.PublicIP)
	newLine := in + "->" + out
	r := VirtualEdgeWeight(node.NodeCongestion.AvgWeightedCache)

	oldLine, ok := g.edges[newLine]
	if ok {
		oldLine.UpdateWeight(r)
	} else {
		g.edges[newLine] = &Edge{
			SourceIp:        in,
			DestinationIp:   out,
			SourceProvider:  node.Provider,
			SourceContinent: node.Continent,
			EdgeWeight:      r,
		}
	}

	// Add edges from node to cloud storage servers
	for _, v := range node.LinksCongestion {
		if v.Target.TargetType == "cloud_storage" {

			pp, _ := util.GetBandwidthPrice(node.Provider, node.Continent, v.Target.Region, g.logger)
			cloudFull := fmt.Sprintf("%s_%s_%s", v.Target.Provider, v.Target.Region, v.Target.ID)
			newLine = out + "->" + cloudFull
			r = PhysicalEdgeWeight(pp, v.PacketLoss)

			oldLine, ok := g.edges[newLine]
			if ok {
				oldLine.UpdateWeight(r)
			} else {
				g.edges[newLine] = &Edge{
					SourceIp:        out,
					DestinationIp:   cloudFull,
					SourceProvider:  node.Provider,
					SourceContinent: node.Continent,
					EdgeWeight:      r,
				}
			}
		}
	}

	// 3. Add inter-node edges: current node's out -> other nodes' in
	for id, other := range g.nodes {
		if id == node.PublicIP {
			continue
		}
		pp, _ := util.GetBandwidthPrice(node.Provider, node.Continent, other.Continent, g.logger)
		var ll float64 = 0
		if val, ok := node.LinksCongestion[id]; ok && val.PacketLoss > 0 {
			ll = val.PacketLoss
		}
		// New node out -> existing node in
		newLine = out + "->" + InNode(id)
		r = PhysicalEdgeWeight(pp, ll)

		oldLine, ok := g.edges[newLine]
		if ok {
			oldLine.UpdateWeight(r)
		} else {
			g.edges[newLine] = &Edge{
				SourceIp:        out,
				DestinationIp:   InNode(id),
				SourceProvider:  node.Provider,
				SourceContinent: node.Continent,
				EdgeWeight:      r,
			}
		}

		pp_, _ := util.GetBandwidthPrice(other.Provider, other.Continent, node.Continent, g.logger)
		// Reverse direction uses the OTHER node's measured loss toward us,
		// not our loss toward it (A->B and B->A link quality differs).
		var ll_ float64 = 0
		if val, ok := other.LinksCongestion[node.PublicIP]; ok && val.PacketLoss > 0 {
			ll_ = val.PacketLoss
		}
		// Existing node out -> new node in
		newLine = OutNode(id) + "->" + in
		r = PhysicalEdgeWeight(pp_, ll_)

		oldLine, ok = g.edges[newLine]
		if ok {
			oldLine.UpdateWeight(r)
		} else {
			g.edges[newLine] = &Edge{
				SourceIp:        OutNode(id),
				DestinationIp:   in,
				SourceProvider:  other.Provider,
				SourceContinent: other.Continent,
				EdgeWeight:      r,
			}
		}
	}
}

func (g *GraphManager) DumpGraph(logPre string) {
	// Print entire topology graph nodes and edges
	//g.logger.Debug("DumpGraph", slog.String("pre", logPre))
	//for _, node := range g.GetNodes() {
	//	g.logger.Debug("Graph Node", slog.String("pre", logPre), slog.Any("node", node))
	//}
	//for _, edge := range g.GetEdges() {
	//	g.logger.Debug("Graph Edge", slog.String("pre", logPre), slog.Any("edge", edge))
	//}
}

// VirtualEdgeWeight is the DQC weight of a node's virtual (in->out) edge:
// W_e = w^R_e · Q_e, with p_e = 0 (paper Sec. 4.2). Q_e is the reported
// stall ratio in [0,1] standing in for the proxy's backlog queue.
func VirtualEdgeWeight(q float64) float64 {
	if q < 0 {
		q = 0
	}
	return WR * q
}

// PhysicalEdgeWeight is the DQC weight of a physical (inter-cloud) edge:
// W_e = V^R · p_e + W_loss · loss, with Q_e ~= 0 (paper Sec. 4.2).
// p_e is the egress bandwidth price ($/GB); loss is the measured packet-loss
// ratio, an auxiliary avoidance signal kept outside the DPP dynamics
// (paper Sec. 8.1.1).
func PhysicalEdgeWeight(price, loss float64) float64 {
	if price < 0 {
		price = 0
	}
	if loss < 0 {
		loss = 0
	}
	if loss > 1 {
		loss = 1
	}
	return VR*price + WLossAux*loss
}
