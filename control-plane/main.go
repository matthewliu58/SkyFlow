package main

import (
	"bytes"
	"context"
	"control-plane/pkg/api"
	"control-plane/pkg/envoy-manager"
	envoy "control-plane/pkg/envoy-manager"
	"control-plane/routing"
	"control-plane/scaling"
	"control-plane/storage"
	"control-plane/sync/etcd-client"
	"control-plane/sync/etcd-server"
	"control-plane/util"
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

// Custom Handler: fixes slog.Context to context.Context, compatible with all Go 1.21+ versions
type SourceHandler struct {
	handler slog.Handler
}

// Handle core fix: change slog.Context to context.Context
func (h *SourceHandler) Handle(ctx context.Context, r slog.Record) error {
	// Capture the call location in the log (skip the current Handler stack frame, get the actual business code location)
	fs := runtime.CallersFrames([]uintptr{r.PC})
	frame, _ := fs.Next()

	// Keep only the file name (remove full path)
	fileName := filepath.Base(frame.File)

	// Add source location fields to the log record
	r.AddAttrs(
		slog.String("file", fileName),          // file name
		slog.Int("line", frame.Line),           // line number
		slog.String("func", frame.Func.Name()), // function name (optional)
	)

	// Pass to underlying TextHandler for output
	return h.handler.Handle(ctx, r)
}

// Below are default implementations of the slog.Handler interface (all corrected to context.Context)
func (h *SourceHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.handler.Enabled(ctx, level)
}

func (h *SourceHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &SourceHandler{handler: h.handler.WithAttrs(attrs)}
}

func (h *SourceHandler) WithGroup(name string) slog.Handler {
	return &SourceHandler{handler: h.handler.WithGroup(name)}
}

func HandleRoutingWatchEvent(
	r *routing.GraphManager,
	eventType string,
	key string,
	val string,
	logger *slog.Logger,
) {
	// Log tracking ID
	logPre := util.GenerateRandomLetters(5)

	// JSON compaction (for log readability only)
	if len(val) > 0 {
		compact := new(bytes.Buffer)
		if err := json.Compact(compact, []byte(val)); err != nil {
			logger.Warn("Failed to compact JSON",
				slog.String("pre", logPre),
				slog.Any("err", err),
			)
		}
	}

	logger.Info("[WATCH] event",
		slog.String("pre", logPre),
		slog.String("eventType", eventType),
		slog.String("key", key),
		slog.String("value", val),
	)

	var tel storage.NetworkTelemetry
	if len(val) > 0 {
		if err := json.Unmarshal([]byte(val), &tel); err != nil {
			logger.Warn("Failed to parse node JSON, skipping",
				slog.String("pre", logPre),
				slog.String("ip", key),
				slog.Any("error", err),
			)
			return
		}
	}

	switch eventType {
	case "CREATE", "UPDATE":
		r.AddNode(&tel, logPre)
		//r.DumpGraph(logPre)

	case "DELETE":
		ip := tel.PublicIP
		if ip == "" {
			// Defensive fallback: derive the IP from the key when the event
			// carried no value, otherwise RemoveNode("") deletes nothing and
			// dead nodes stay in the graph forever.
			ip = strings.TrimPrefix(key, "/routing/")
		}
		r.RemoveNode(ip, logPre)
		//r.DumpGraph(logPre)

	default:
		logger.Warn("[WATCH] UNKNOWN eventType",
			slog.String("pre", logPre),
			slog.String("eventType", eventType),
			slog.String("key", key),
		)
	}
}

func main() {

	// Create log directory (same level as pkg)
	logDir := filepath.Join(".", "log")
	if err := os.MkdirAll(logDir, os.ModePerm); err != nil {
		panic("Failed to create log directory: " + err.Error())
	}

	logFilePath := filepath.Join(logDir, "app.log")
	logFilePath1 := filepath.Join(logDir, "envoy.log")

	logFile, err := os.OpenFile(logFilePath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0666)
	if err != nil {
		panic("Failed to open log file: " + err.Error())
	}
	logFile1, err := os.OpenFile(logFilePath1, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0666)
	if err != nil {
		panic("Failed to open log file: " + err.Error())
	}

	// 2. Configure base TextHandler (preserve original Level etc. config)
	baseHandler := slog.NewTextHandler(logFile, &slog.HandlerOptions{
		Level:     slog.LevelInfo, // log level
		AddSource: true,           // must be enabled! otherwise file name/line number cannot be obtained
	})
	baseHandler1 := slog.NewTextHandler(logFile1, &slog.HandlerOptions{
		Level:     slog.LevelInfo, // log level
		AddSource: true,           // must be enabled! otherwise file name/line number cannot be obtained
	})

	// 3. Wrap as custom SourceHandler (add file name, line number, function name)
	logger := slog.New(&SourceHandler{handler: baseHandler})
	logger1 := slog.New(&SourceHandler{handler: baseHandler1})

	// 4. Set as global logger (optional, effective across the entire project)
	// Only one default: logger1 (envoy.log) is passed explicitly where needed;
	// calling SetDefault twice made the envoy logger swallow all app logs.
	slog.SetDefault(logger)

	// Init marker
	logPre := "init"

	// Read config file
	util.Config_, err = util.ReadYamlConfig(logger)
	if err != nil {
		logger.Error("Failed to read config file",
			slog.String("pre", logPre),
			slog.Any("err", err.Error()))
		return
	}
	uu := util.Config_
	logger.Info("Config file loaded successfully", slog.String("pre", logPre),
		slog.Any("config", uu))
	envoy_manager.EnvoyPath = uu.EnvoyPath
	envoy_manager.EnvoyLog = uu.EnvoyLog
	scaling.InitScalingConfig()

	// Initialize bandwidth cost info
	err = util.LoadBandwidthCost(logger)
	if err != nil {
		logger.Error("Failed to load bandwidth cost", slog.String("pre", logPre),
			slog.Any("err", err.Error()))
		return
	}

	// Start etcd server side
	if uu.ServerIP != "" {
		// Use IP as suffix for node name to ensure uniqueness
		nodeName := "etcd-" + strings.ReplaceAll(uu.ServerIP, ".", "-")
		// Clean up residual data
		_ = os.RemoveAll(uu.DataDir)
		// Start etcd server
		etcdServer, err := etcd_server.StartEmbeddedEtcd(uu.ServerList, uu.ServerIP,
			uu.DataDir, nodeName, logPre, logger)
		if err != nil {
			logger.Error("Failed to start embedded etcd",
				slog.String("pre", logPre), slog.Any("err", err))
			return // etcdServer is nil here; continuing would panic on deferred Close
		}
		defer etcdServer.Close()
	}

	// Initialize etcd client
	var serverIps []string
	if len(uu.ServerList) > 0 {
		for _, v := range uu.ServerList {
			serverIps = append(serverIps, v+":2379")
		}
	} else {
		logger.Error("Failed to get serverIps", slog.String("pre", logPre),
			slog.Any("serverIps", serverIps))
		return
	}
	cli, err := etcd_client.NewEtcdClient(serverIps, 5*time.Second)
	if err != nil {
		logger.Error("Failed to connect to etcd", slog.String("pre", logPre), slog.Any("err", err))
		return
	} else {
		logger.Info("Etcd Client connected", slog.String("pre", logPre), slog.Any("serverIps", serverIps))
	}
	defer cli.Close()

	// 1. Get all node probe tasks for cloud storage servers
	api.CloudStorageMap, err = api.LoadCloudStorageTargetsFromExeDir()
	if err != nil {
		logger.Error("Failed to load cloud storage targets", slog.String("pre", logPre),
			slog.Any("err", err.Error()))
		return
	} else {
		logger.Info("Load cloud storage targets success", slog.String("pre", logPre),
			slog.Any("targets", api.CloudStorageMap))
	}

	// Get full prefix info then initialize routing map
	r := routing.NewGraphManager(logger)
	nodeMap, err := etcd_client.GetPrefixAll(cli, "/routing/", logPre, logger)
	if err != nil {
		logger.Warn("Failed to get full prefix info", slog.String("pre", logPre), slog.Any("err", err))
	} else {
		logger.Info("Full prefix info retrieved successfully", slog.String("pre", logPre), slog.Any("nodeMap", nodeMap))
		for k, nodeJson := range nodeMap {
			var tel storage.NetworkTelemetry
			if err = json.Unmarshal([]byte(nodeJson), &tel); err != nil {
				logger.Warn("Failed to parse node JSON, skipping", slog.String("pre", logPre),
					slog.String("ip", k), slog.Any("err", err))
				continue
			}
			r.AddNode(&tel, logPre)
			//r.DumpGraph(logPre)
		}
	}

	// Watch /routing/ prefix to update routing map
	etcd_client.WatchPrefix(cli, "/routing/",
		func(eventType, key, val string, logger *slog.Logger) {
			HandleRoutingWatchEvent(r, eventType, key, val, logger)
		}, logger)

	// Start virtual queue logic
	exe, _ := os.Executable()
	storageDir := filepath.Join(filepath.Dir(exe), "vm_storage")
	logger.Info(
		"using storage directory",
		slog.String("pre", logPre),
		slog.String("storageDir", storageDir),
	)
	s, err := storage.NewFileStorage(storageDir, 0, logPre, logger)
	if err != nil {
		logger.Error("Failed to create file storage",
			slog.String("pre", logPre), slog.Any("err", err))
		return
	}
	queue := util.NewFixedQueue(20, logger)
	go storage.CalcClusterWeightedAvg(s, 30*time.Second, cli, queue, logPre, logger)

	// Start Envoy
	// 1. Fixed config file path
	configPath := uu.EnvoyConfig
	// 2. Create Envoy operator (fixed management address + config path)
	operator := envoy.NewEnvoyOperator("http://127.0.0.1:9901", configPath)
	// Initialize global config (management port 9901)
	_ = operator.InitEnvoyGlobalConfig(uu, 9901, logPre, logger)
	err = operator.StartFirstEnvoy(logPre, logger, logger1)
	if err != nil {
		logger.Error("Failed to start first Envoy", slog.String("pre", logPre), slog.Any("err", err))
		//todo temporarily disabled: testing routing without Envoy
		//return
	}

	// Elastic scaling
	es := scaling.NewScaler("", nil, queue, logPre, logger)
	es.StartAutoScalingTicker(logPre)

	// Initialize Gin router
	router := gin.Default()
	router.GET("/health", func(c *gin.Context) { c.JSON(http.StatusOK, "success") })

	// Collect reported proxy node info
	api.InitVmReceiveAPIRouter(router, s, logger)
	// Update Envoy config
	api.InitEnvoyAPIRouter(router, operator, logger, logger1)
	// Dispatch probe tasks & probe results go through VM reporting endpoint
	api.InitNodeProbeRouter(router, cli, logger)
	// Client endpoint to get bulk transfer path info
	api.InitUserRoutingRouter(router, r, logger)
	// Manual scaling control endpoint
	api.InitManualScalingRouter(router, es, logger, logger1)

	logger.Info("API server started successfully", slog.String("pre", logPre), slog.String("port", ":8081")) // Start API server
	if err := router.Run(":8081"); err != nil {
		logger.Error("Failed to start API server", slog.String("pre", logPre), slog.Any("err", err))
		return
	}
}
