package api

import (
	envoymanager2 "control-plane/pkg/envoy-manager"
	"control-plane/util"
	"log/slog"
	"net/http"

	"github.com/gin-gonic/gin"
)

// EnvoyPortAPIHandler handles Envoy port API requests
type EnvoyPortAPIHandler struct {
	operator *envoymanager2.EnvoyOperator
	logger   *slog.Logger
	logger1  *slog.Logger
}

// NewEnvoyPortAPIHandler creates an API handler instance
func NewEnvoyPortAPIHandler(operator *envoymanager2.EnvoyOperator, logger *slog.Logger) *EnvoyPortAPIHandler {
	return &EnvoyPortAPIHandler{
		operator: operator,
		logger:   logger,
	}
}

// HandleEnvoyPortCreate handles Envoy port creation request (POST /envoy/port/create)
func (h *EnvoyPortAPIHandler) HandleEnvoyPortCreate(c *gin.Context) {
	var req envoymanager2.EnvoyPortCreateReq

	pre := util.GenerateRandomLetters(5)
	h.logger.Info("HandleEnvoyPortCreate", slog.String("pre", pre))

	if err := c.ShouldBindJSON(&req); err != nil {
		h.logger.Error("Failed to bind create port request", "error", err)
		c.JSON(http.StatusBadRequest, envoymanager2.APICommonResp{
			Code:    400,
			Message: "Invalid parameters: " + err.Error(),
		})
		return
	}

	// Create/update port (config file written to /home/matth/envoy.yaml)
	portCfg, err := h.operator.CreateOrUpdateEnvoyPort(req, pre, h.logger, h.logger1)
	if err != nil {
		h.logger.Error("Failed to create Envoy port", "port", req.Port, "error", err)
		c.JSON(http.StatusInternalServerError, envoymanager2.APICommonResp{
			Code:    500,
			Message: "Failed to create port: " + err.Error(),
		})
		return
	}

	c.JSON(http.StatusOK, envoymanager2.APICommonResp{
		Code:    0,
		Message: "Port created/updated successfully",
		Data:    portCfg,
	})
}

// HandleEnvoyPortDisable handles Envoy port disable request (POST /envoy/port/disable)
func (h *EnvoyPortAPIHandler) HandleEnvoyPortDisable(c *gin.Context) {

	pre := util.GenerateRandomLetters(5)
	h.logger.Info("HandleEnvoyPortDisable", slog.String("pre", pre))

	var req envoymanager2.EnvoyPortDisableReq
	if err := c.ShouldBindJSON(&req); err != nil {
		h.logger.Error("绑定禁用端口请求失败", "error", err)
		c.JSON(http.StatusBadRequest, envoymanager2.APICommonResp{
			Code:    400,
			Message: "Invalid parameters: " + err.Error(),
		})
		return
	}

	// Disable port
	if err := h.operator.DisableEnvoyPort(req.Port, pre, h.logger, h.logger1); err != nil {
		h.logger.Error("Failed to disable Envoy port", "port", req.Port, "error", err)
		c.JSON(http.StatusInternalServerError, envoymanager2.APICommonResp{
			Code:    500,
			Message: "Failed to disable port: " + err.Error(),
		})
		return
	}

	c.JSON(http.StatusOK, envoymanager2.APICommonResp{
		Code:    0,
		Message: "Port disabled successfully",
	})
}

// HandleEnvoyPortQuery handles Envoy port query request (GET /envoy/port/query)
func (h *EnvoyPortAPIHandler) HandleEnvoyCfgQuery(c *gin.Context) {

	// Query port configuration
	cfg, err := h.operator.GetCurrentConfig()
	if err != nil {
		h.logger.Error("Failed to query Envoy config", "error", err)
		c.JSON(http.StatusNotFound, envoymanager2.APICommonResp{
			Code:    404,
			Message: "Envoy config not found: " + err.Error(),
		})
		return
	}

	c.JSON(http.StatusOK, envoymanager2.APICommonResp{
		Code:    0,
		Message: "Envoy config queried successfully",
		Data:    cfg,
	})
}

func (o *EnvoyPortAPIHandler) UpdateGlobalTargetAddrsHandler(c *gin.Context) {

	pre := util.GenerateRandomLetters(5)
	o.logger.Info("Update envoy target addrs", slog.String("pre", pre))

	// 1. Bind and validate request body
	var req []envoymanager2.EnvoyTargetAddr
	if err := c.ShouldBindJSON(&req); err != nil {
		o.logger.Error("Invalid request body", slog.String("pre", pre), "error", err)
		c.JSON(http.StatusOK, envoymanager2.APICommonResp{
			Code:    400,
			Message: err.Error(),
			Data:    nil,
		})
		return
	}

	action := c.GetHeader("Action")
	o.logger.Info("action and addr", slog.String("pre", pre),
		slog.String("action", action), slog.Any("addr", req))

	if action == "" {
		o.logger.Error("Invalid request body", slog.String("pre", pre), slog.String("action", action))
		c.JSON(http.StatusOK, envoymanager2.APICommonResp{
			Code:    400,
			Message: "Invalid Action parameter",
			Data:    nil,
		})
		return
	}

	// 2. Call core method to update configuration
	if err := o.operator.UpdateGlobalTargetAddrs(req, action, pre, o.logger, o.logger1); err != nil {
		o.logger.Error("Failed to update target addrs", slog.String("pre", pre), "error", err)
		c.JSON(http.StatusInternalServerError, envoymanager2.APICommonResp{
			Code:    500,
			Message: err.Error(),
			Data:    nil,
		})
		return
	}

	// 3. Return success response
	o.logger.Info("Update envoy target addrs success", slog.String("pre", pre), "target_addrs", req)
	c.JSON(http.StatusOK, envoymanager2.APICommonResp{
		Code:    200,
		Message: "Backend addresses updated successfully",
		Data:    nil,
	})
}

func (o *EnvoyPortAPIHandler) GetPortBandwidthConfigHandler(c *gin.Context) {
	cfgCopy, err := o.operator.GetCurrentConfig()
	config := make(map[int]int64)
	if err != nil {
		c.JSON(http.StatusOK, config)
		return
	}
	for _, port := range cfgCopy.Ports {
		config[port.Port] = port.RateLimit.Bandwidth
	}
	c.JSON(http.StatusOK, config)
}

// InitEnvoyAPIRouter initializes Envoy port API router (matth directory path hardcoded)
func InitEnvoyAPIRouter(router *gin.Engine, operator *envoymanager2.EnvoyOperator, logger, logger1 *slog.Logger) {

	// 3. Create API handler
	handler := NewEnvoyPortAPIHandler(operator, logger)

	// 4. Register routes
	envoyGroup := router.Group("/envoy/port")
	{
		envoyGroup.POST("/create", handler.HandleEnvoyPortCreate)
		envoyGroup.POST("/disable", handler.HandleEnvoyPortDisable)
	}
	envoyGroup1 := router.Group("/envoy/cfg")
	{
		envoyGroup1.POST("/setTargetIps", handler.UpdateGlobalTargetAddrsHandler)
		envoyGroup1.GET("/query", handler.HandleEnvoyCfgQuery)
	}
	envoyGroup2 := router.Group("/config")
	{
		envoyGroup2.GET("/port_bandwidth", handler.GetPortBandwidthConfigHandler)
	}
}
