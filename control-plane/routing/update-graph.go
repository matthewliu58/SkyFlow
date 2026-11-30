package routing

import (
	"control-plane/storage"
	"control-plane/util"
	"fmt"
	"log/slog"
	"math"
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
	r := EdgeRisk(node.NodeCongestion.AvgWeightedCache, 0, 0,
		logPre+"-"+newLine, g.logger)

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
	//g.logger.Info("EdgeRisk", slog.String("pre", logPre), in + "->" + out, r)

	// Add edges from node to cloud storage servers
	for _, v := range node.LinksCongestion {
		if v.Target.TargetType == "cloud_storage" {

			pp, _ := util.GetBandwidthPrice(node.Provider, node.Continent, v.Target.Region, g.logger)
			cloudFull := fmt.Sprintf("%s_%s_%s", v.Target.Provider, v.Target.Region, v.Target.ID)
			newLine = out + "->" + cloudFull
			r = EdgeRisk(0, pp, v.PacketLoss, logPre+"-"+newLine, g.logger)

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
			//g.logger.Info("EdgeRisk", slog.String("pre", logPre), out+"->"+cloudFull, r)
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
		r = EdgeRisk(0, pp, ll, logPre+"-"+newLine, g.logger)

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
		//g.logger.Info("EdgeRisk", slog.String("pre", logPre), out+"->"+InNode(id), r)

		pp_, _ := util.GetBandwidthPrice(other.Provider, other.Continent, node.Continent, g.logger)
		// Reverse direction uses the OTHER node's measured loss toward us,
		// not our loss toward it (A->B and B->A link quality differs).
		var ll_ float64 = 0
		if val, ok := other.LinksCongestion[node.PublicIP]; ok && val.PacketLoss > 0 {
			ll_ = val.PacketLoss
		}
		// Existing node out -> new node in
		newLine = OutNode(id) + "->" + in
		r = EdgeRisk(0, pp_, ll_, logPre+"-"+newLine, g.logger)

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
		//g.logger.Info("EdgeRisk", slog.String("pre", logPre), OutNode(id)+"->"+in, r)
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

// EdgeRisk computes the unified risk score for both virtual and physical edges.
func EdgeRisk(cacheUtil, cost, lossRate float64, pre string, l *slog.Logger) float64 {

	l.Info("EdgeRisk", slog.String("pre", pre), slog.Float64("cacheUtil", cacheUtil),
		slog.Float64("cost", cost), slog.Float64("lossRate", lossRate))

	const (
		// -------- Cache Configuration --------
		cacheThreshold = 0.6
		cacheMax       = 1.0

		// -------- Cost Configuration --------
		costMax = 0.15

		// -------- Loss Sensitivity Configuration --------
		lossInflection = 0.05
		lossSharpness  = 40.0

		// -------- Core Weights --------
		wCoreCache = 0.5
		wCoreLoss  = 0.5

		// -------- Cost Preferences --------
		baseCostPref    = 0.4 // Base cost weight
		maxCostPref     = 0.6 // Max cost weight when network is excellent
		healthThreshold = 0.2 // coreRisk < 0.2 = network is very healthy
	)

	// Cache risk
	var cacheRisk float64
	if cacheUtil > cacheThreshold {
		excess := cacheUtil - cacheThreshold
		maxExcess := cacheMax - cacheThreshold
		cacheRisk = math.Pow(excess/maxExcess, 1.5)
	}

	// Cost risk
	var costRisk float64
	if cost > 0 {
		costRisk = cost / costMax
		if costRisk > 1.0 {
			costRisk = 1.0
		}
	}

	// Loss risk
	var lossRisk float64
	if lossRate > 0 {
		if lossRate >= 1.0 {
			return 1.0
		}
		x := lossSharpness * (lossRate - lossInflection)
		lossRisk = 1.0 / (1.0 + math.Exp(-x))
	}

	// System risk (cache + loss, equal weights)
	coreSurvival := (1 - wCoreCache*cacheRisk) * (1 - wCoreLoss*lossRisk)
	coreRisk := 1 - coreSurvival

	// Cost weight
	var wCost float64
	if coreRisk <= healthThreshold {
		// Network is very healthy -> increase cost weight (up to maxCostPref)
		health := 1 - (coreRisk / healthThreshold)
		wCost = baseCostPref + (maxCostPref-baseCostPref)*health
	} else {
		// Network is average/poor -> use base weight, cost is not important
		wCost = baseCostPref
	}

	totalRisk := coreRisk + (1.0-coreRisk)*wCost*costRisk
	if totalRisk > 1.0 {
		totalRisk = 1.0
	}

	l.Info("EdgeRisk result", slog.String("pre", pre), slog.Float64("cacheRisk", cacheRisk),
		slog.Float64("lossRisk", lossRisk), slog.Float64("coreRisk", coreRisk),
		slog.Float64("wCost", wCost), slog.Float64("totalRisk", totalRisk))

	return totalRisk
}
