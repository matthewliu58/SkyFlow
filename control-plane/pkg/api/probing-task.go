package api

import (
	model "control-plane/model"
	"control-plane/storage"
	etcd_client "control-plane/sync/etcd-client"
	"control-plane/util"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"

	"github.com/gin-gonic/gin"
	clientv3 "go.etcd.io/etcd/client/v3"
)

const (
	probeTargets = "probe-targets.json"
	CloudStorage = "cloud_storage"
	Node         = "node"
)

var (
	CloudStorageMap map[string]CloudStorageTarget
)

// NodeProbeAPIHandler provides interface for getting node probing tasks
type NodeProbeAPIHandler struct {
	etcdClient *clientv3.Client
	logger     *slog.Logger
}

type CloudStorageTarget struct {
	Provider string `json:"provider"`
	IP       string `json:"ip"`
	Port     int    `json:"port"`
	Region   string `json:"region"`
	ID       string `json:"id"`
}

// LoadCloudStorageTargets reads probe-targets.json from the executable's
// directory, falling back to the working directory. The fallback matters for
// `go run`, where the binary lives in a temporary build dir without the file.
func LoadCloudStorageTargets() (map[string]CloudStorageTarget, error) {
	exePath, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("get executable path failed: %w", err)
	}

	candidates := []string{filepath.Join(filepath.Dir(exePath), probeTargets)}
	if cwd, err := os.Getwd(); err == nil {
		candidates = append(candidates, filepath.Join(cwd, probeTargets))
	}

	var data []byte
	var readErr error
	for _, path := range candidates {
		data, readErr = os.ReadFile(path)
		if readErr == nil {
			break
		}
	}
	if readErr != nil {
		return nil, fmt.Errorf("read cloud storage targets file failed (tried %v): %w", candidates, readErr)
	}

	var targets []CloudStorageTarget
	if err := json.Unmarshal(data, &targets); err != nil {
		return nil, fmt.Errorf("unmarshal cloud storage targets failed: %w", err)
	}

	cloudStorageMap := make(map[string]CloudStorageTarget)
	for _, v := range targets {
		cloudStorageMap[v.IP] = v
	}

	return cloudStorageMap, nil
}

// NewNodeProbeAPIHandler initializes the handler
func NewNodeProbeAPIHandler(cli *clientv3.Client, logger *slog.Logger) *NodeProbeAPIHandler {
	return &NodeProbeAPIHandler{
		etcdClient: cli,
		logger:     logger,
	}
}

// GetProbeTasks handles GET /api/v1/probe/tasks
// Returns the current probing tasks for all nodes
func (h *NodeProbeAPIHandler) GetProbeTasks(c *gin.Context) {
	resp := model.ApiResponse{
		Code: 500,
		Msg:  "Internal server error",
		Data: nil,
	}

	pre := util.GenerateRandomLetters(5)

	// 1. Get all nodes from Etcd
	nodeMap, err := etcd_client.GetPrefixAll(h.etcdClient, "/routing/", pre, h.logger)
	if err != nil {
		resp.Code = 500
		resp.Msg = "Failed to get node information: " + err.Error()
		c.JSON(http.StatusOK, resp)
		h.logger.Error(resp.Msg)
		return
	}

	// 2. Parse each node JSON and generate targets list
	var tasks []model.ProbeTask
	//ip_, _ := util.GetPublicIP()
	ip_ := util.Config_.Node.IP.Public
	for k, nodeJson := range nodeMap {
		var telemetry storage.NetworkTelemetry
		if err := json.Unmarshal([]byte(nodeJson), &telemetry); err != nil {
			h.logger.Warn("Failed to parse node JSON, skipping", slog.String("pre", pre),
				slog.String("ip", k), slog.Any("error", err))
			continue
		}

		if telemetry.PublicIP == ip_ {
			continue
		}

		// Select controller as node proxy for probing
		tasks = append(tasks, model.ProbeTask{
			TargetType: Node,
			Provider:   telemetry.Provider,
			IP:         telemetry.PublicIP,
			Port:       8081,
			Region:     telemetry.Continent,
		})
	}

	for _, v := range CloudStorageMap {
		tasks = append(tasks, model.ProbeTask{
			TargetType: CloudStorage,
			Provider:   v.Provider,
			IP:         v.IP,
			Port:       v.Port,
			Region:     v.Region,
			ID:         v.ID,
		})
	}

	// 3. Return JSON
	resp.Code = 200
	resp.Msg = "Successfully retrieved node probing tasks"
	resp.Data = tasks
	c.JSON(http.StatusOK, resp)
}

// InitNodeProbeRouter initializes routes
func InitNodeProbeRouter(router *gin.Engine, cli *clientv3.Client, logger *slog.Logger) *gin.Engine {
	r := router
	apiV1 := r.Group("/api/v1")
	{
		probeGroup := apiV1.Group("/probe")
		{
			handler := NewNodeProbeAPIHandler(cli, logger)
			probeGroup.GET("/tasks", handler.GetProbeTasks)
		}
	}
	return r
}
