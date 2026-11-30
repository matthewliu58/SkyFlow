package storage

import (
	"control-plane/model"
	etcd_client "control-plane/sync/etcd-client"
	"control-plane/util"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"
)

// VMWeightedAvgResult encapsulates weighted cache average calculation result (struct for sending to Etcd)
//type NodeWeightedAvgResult struct {
//	WeightedAvg        float64   `json:"weighted_avg"`
//	TotalWeightedCache float64   `json:"total_weighted_cache"`
//	TotalActiveConns   float64   `json:"total_active_conns"`
//	VMCount            int       `json:"vm_count"`
//	CalculateTime      time.Time `json:"calculate_time"`
//
//	// Node info
//	PublicIP  string `json:"public_ip"`
//	Provider  string `json:"provider"`
//	Continent string `json:"continent"`
//}

// Node congestion metrics
type NodeCongestionInfo struct {
	AvgWeightedCache   float64   `json:"avg_weighted_cache"`   // Connection-weighted stall (backpressure) ratio [0,1]
	TotalWeightedCache float64   `json:"total_weighted_cache"` // Σ(active_conn × stall_ratio)
	TotalActiveConn    float64   `json:"total_active_conn"`    // Node total active connections
	VMCount            int       `json:"vm_count"`             // Node VM count
	CalculateTime      time.Time `json:"calculate_time"`       // Calculation time
}

// Link congestion info
type LinkCongestionInfo struct {
	TargetIP       string          `json:"target_ip"` // Target node IP
	Target         model.ProbeTask `json:"target"`
	PacketLoss     float64         `json:"packet_loss"`     // Packet loss rate, percentage
	WeightedCache  float64         `json:"weighted_cache"`  // Link cache status (optional)
	AverageLatency float64         `json:"average_latency"` // Average latency (ms)
	BandwidthUsage float64         `json:"bandwidth_usage"` // Bandwidth usage (optional percentage)
}

// Node telemetry data
type NetworkTelemetry struct {
	NodeCongestion  NodeCongestionInfo            `json:"node_congestion"`  // Node congestion metrics
	PublicIP        string                        `json:"public_ip"`        // Node public IP
	Provider        string                        `json:"provider"`         // Cloud provider
	Continent       string                        `json:"continent"`        // Continent
	LinksCongestion map[string]LinkCongestionInfo `json:"links_congestion"` // Link congestion info from node to other nodes
}

func CalcClusterWeightedAvg(fs *FileStorage, interval time.Duration,
	etcdClient *clientv3.Client, queue *util.FixedQueue, logPre string, logger *slog.Logger) {
	// 1. Create inline ticker
	ticker := time.NewTicker(interval)
	defer ticker.Stop() // Clean up ticker when program exits

	// 2. Log startup info
	logger.Info("Periodic weighted calculation started", slog.String("pre", logPre),
		slog.Duration("interval", interval), slog.String("storageDir", fs.storageDir))

	// 3. Infinite loop, periodically trigger core logic (reuse GetAll())
	for {
		// Wait for ticker signal, execute calculation at interval
		<-ticker.C

		logPre := util.GenerateRandomLetters(5)

		// 4. Reuse GetAll() to fetch all VMReport data (latest per VM)
		allReports, err := fs.GetAll(logPre)
		if err != nil {
			logger.Warn("GetAll failed, skipping this calculation", slog.String("pre", logPre), slog.Any("err", err))
			continue
		}

		// 5. Aggregate node congestion and per-link averages (pure helper, unit-tested)
		nodeCong, linkMap := aggregateReports(allReports)
		logger.Info("Aggregated congestion", slog.String("pre", logPre),
			slog.Any("node", nodeCong), slog.Any("links", linkMap))

		// Populate result struct
		result := NetworkTelemetry{
			NodeCongestion:  nodeCong,
			LinksCongestion: linkMap,
			PublicIP:        util.Config_.Node.IP.Public,
			Provider:        util.Config_.Node.Provider,
			Continent:       util.Config_.Node.Continent,
		}

		// 4. Serialize struct to JSON (Etcd stores binary data, JSON format is easy to parse)
		jsonData, err := json.MarshalIndent(result, "", "  ")
		if err != nil {
			logger.Warn("Struct JSON serialization failed, skip sending", slog.String("pre", logPre), slog.Any("err", err))
			continue
		}
		logger.Info("Struct JSON serialization succeeded", slog.String("pre", logPre), slog.String("data", string(jsonData)))

		// 5. Send (write) data to Etcd (*clientv3.Client core operation)
		//ip, _ := util.GetPublicIP()
		ip := util.Config_.Node.IP.Public
		key := fmt.Sprintf("/routing/%s", ip)
		//etcd_client.PutKey(etcdClient, key, string(jsonData), logPre, logger)
		_ = etcd_client.PutKeyWithLease(etcdClient, key, string(jsonData), int64(60*expireTime), logPre, logger)

		// Push to queue for auto scaling preparation
		queue.Push(result)
		queue.Print(logPre)

		logger.Info("Periodic calculation completed", slog.String("pre", logPre), slog.String("data", string(jsonData)))
	}
}

// aggregateReports computes node congestion and per-link averages from the
// latest report of each VM. Node congestion uses the proxy StallRatio ([0,1],
// blocked-write time / transfer time): the routing edge weights and the
// scaling FSM consume these values as ratios, so the signal must be a true
// ratio, not a byte quantity like process RSS.
func aggregateReports(allReports []*model.VMReport) (NodeCongestionInfo, map[string]LinkCongestionInfo) {
	// Temporary per-link accumulator
	type linksCongestion struct {
		TargetIP         string
		PacketLosses     []float64
		AverageLatencies []float64
		ProbeTask        model.ProbeTask
	}

	var (
		totalWeightedCache float64 // Σ(ActiveConnections × StallRatio)
		totalActiveConn    float64 // Σ(ActiveConnections)
	)
	totalLinksCong := make(map[string]linksCongestion)

	for _, report := range allReports {
		activeConn := float64(report.Queue.ActiveConnections)
		totalWeightedCache += activeConn * report.Queue.StallRatio
		totalActiveConn += activeConn
		for _, v := range report.Link {
			t := totalLinksCong[v.TargetIP]
			t.TargetIP = v.TargetIP
			t.ProbeTask = v.Target
			t.PacketLosses = append(t.PacketLosses, v.PacketLoss)
			t.AverageLatencies = append(t.AverageLatencies, v.AverageLatency)
			totalLinksCong[v.TargetIP] = t
		}
	}

	// Avoid division by zero
	var avgWeightedCache float64
	if totalActiveConn > 0 {
		avgWeightedCache = totalWeightedCache / totalActiveConn
	} else {
		totalWeightedCache = 0
	}

	// Simple average per link across reporting VMs
	linkMap := make(map[string]LinkCongestionInfo, len(totalLinksCong))
	for k, vs := range totalLinksCong {
		var avgLoss, avgLatency float64
		for _, v := range vs.PacketLosses {
			avgLoss += v
		}
		if len(vs.PacketLosses) > 0 {
			avgLoss /= float64(len(vs.PacketLosses))
		}
		for _, v := range vs.AverageLatencies {
			avgLatency += v
		}
		if len(vs.AverageLatencies) > 0 {
			avgLatency /= float64(len(vs.AverageLatencies))
		}
		linkMap[k] = LinkCongestionInfo{TargetIP: k, PacketLoss: avgLoss,
			Target: vs.ProbeTask, AverageLatency: avgLatency}
	}

	return NodeCongestionInfo{
		AvgWeightedCache:   avgWeightedCache,
		TotalWeightedCache: totalWeightedCache,
		TotalActiveConn:    totalActiveConn,
		VMCount:            len(allReports),
		CalculateTime:      time.Now(),
	}, linkMap
}
