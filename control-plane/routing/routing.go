package routing

import (
	"control-plane/storage"
	"fmt"
	"log/slog"
	"math"
	"strings"
)

type Path struct {
	path []string
	cost float64
}

type PathInfo struct {
	Hops string `json:"hops"`
	Rate int64  `json:"rate"`
	//Weight int64  `json:"weight"`
}

type RoutingInfo struct {
	Routing []PathInfo `json:"routing"`
}

type EndPoint struct {
	IP       string `json:"ip"`
	Provider string `json:"provider"`
	Region   string `json:"region"`
	ID       string `json:"id"`
}

type EndPoints struct {
	Source EndPoint `json:"source"`
	Dest   EndPoint `json:"dest"`
}

// Input: client region and cloud storage region
func (g *GraphManager) Routing(endPoints EndPoints, pre string, logger *slog.Logger) RoutingInfo {

	logger.Info("Routing", slog.String("pre", pre), slog.Any("endPoints", endPoints))

	// Get all nodes
	allNodes := g.GetNodes()

	// Filter start and end nodes by continent && find optimal path
	var startNodes []*storage.NetworkTelemetry

	// TODO: Should we prefer same provider?
	for _, node := range allNodes {
		// Proxy deployed client logic, prefer local node
		if node.PublicIP == endPoints.Source.IP {
			startNodes = append(startNodes, node)
			break
		}
		if node.Continent == endPoints.Source.Region {
			startNodes = append(startNodes, node)
		}
	}

	// TODO: Provide routing even if client region has no coverage
	if len(startNodes) == 0 {
		logger.Warn("No nodes found for start continent", slog.String("pre", pre))
		return RoutingInfo{}
	}

	serverFull := fmt.Sprintf("%s_%s_%s", endPoints.Dest.Provider, endPoints.Dest.Region, endPoints.Dest.ID)

	// Iterate start × end node combinations to find shortest path
	var bestPath []string
	var tempPaths []Path
	minCost := math.Inf(1)
	for _, sNode := range startNodes {
		path, cost := g.Dijkstra(InNode(sNode.PublicIP), serverFull)
		if path == nil {
			continue
		}
		tempPaths = append(tempPaths, Path{path, cost})
		if len(path) > 0 && cost < minCost {
			minCost = cost
			bestPath = path
		}
	}
	logger.Info("All candidate paths", slog.String("pre", pre),
		slog.String("paths", fmt.Sprintf("%+v", tempPaths)))

	if len(bestPath) == 0 {
		logger.Warn("No cloud node found", slog.String("pre", pre), slog.String("serverFull", serverFull))
		return RoutingInfo{}
	}

	// Output results
	if len(bestPath) == 0 {
		logger.Warn("No path found between continents", slog.String("pre", pre),
			slog.String("startContinent", endPoints.Source.Region),
			slog.String("endContinent", serverFull))
	} else {
		logger.Info("Shortest path found", slog.String("pre", pre),
			slog.String("startContinent", endPoints.Source.Region),
			slog.String("endContinent", serverFull),
			slog.Any("path", bestPath), slog.Any("totalRisk", minCost))
	}

	var hops []string
	hopMap := make(map[string]string)
	for _, h := range bestPath {
		tempIP := strings.Split(h, "-")[0]
		if _, ok := hopMap[tempIP]; !ok {
			hops = append(hops, tempIP)
			hopMap[tempIP] = tempIP
		}
	}
	var hops_ []string
	for i := 0; i < len(hops)-1; i++ { // Exclude last hop, will be replaced with real ip:port
		hops_ = append(hops_, hops[i]+":8090") //gateway port
	}
	merged := strings.Join(hops_, ",")
	merged += "," + endPoints.Dest.IP

	// Calculate rate
	var paths []PathInfo
	rate := ComputeAdmissionRate(Task{WeightU: 1, MinRate: 10, MaxRate: 20}, minCost, 1.0, 100, pre, g.logger)
	paths = append(paths, PathInfo{Hops: merged, Rate: int64(rate)})
	rout := RoutingInfo{Routing: paths}

	logger.Info("routing result", slog.String("pre", pre), slog.Any("rout", rout))
	return rout
}
