package api

import (
	model "control-plane/model"
	"control-plane/scaling"
	"control-plane/util"
	"encoding/json"
	"log/slog"
	"net/http"

	"github.com/gin-gonic/gin"
)

// ManualScalingRequest HTTP request body
type ManualScalingRequest struct {
	Action   string `json:"action"` // scale_up, start, sleep, release, attach_envoy
	PublicIP string `json:"public_ip"`
	VMName   string `json:"vm_name"`
	//Count  int    `json:"count,omitempty"` // Scale count, only for scale_up
}

// ManualScalingAPIHandler encapsulates manual scaling API logic
type ManualScalingAPIHandler struct {
	Scaler  *scaling.Scaler
	Logger  *slog.Logger
	logger1 *slog.Logger
}

// NewManualScalingAPIHandler initializes the handler
func NewManualScalingAPIHandler(s *scaling.Scaler, logger, logger1 *slog.Logger) *ManualScalingAPIHandler {
	return &ManualScalingAPIHandler{Scaler: s, Logger: logger, logger1: logger1}
}

// PostManualScaling 处理 POST /api/v1/scaling/manual
func (h *ManualScalingAPIHandler) PostManualScaling(c *gin.Context) {
	resp := model.ApiResponse{
		Code: 200,
		Msg:  "OK",
		Data: nil,
	}
	pre := util.GenerateRandomLetters(5)
	// Parse request body
	var req ManualScalingRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Code = 400
		resp.Msg = err.Error()
		c.JSON(http.StatusOK, resp)
		h.Logger.Error("Failed to parse ManualScalingRequest", slog.String("pre", pre), slog.Any("error", err))
		return
	}

	b, _ := json.Marshal(req)
	h.Logger.Info("ManualScalingRequest", slog.String("pre", pre), slog.String("data", string(b)))

	// Execute manual operation
	h.Scaler.ManualScaling(pre, req.Action, req.PublicIP, req.VMName)

	// Return result
	c.JSON(http.StatusOK, resp)
}

// InitManualScalingRouter registers manual scaling routes
func InitManualScalingRouter(router *gin.Engine, s *scaling.Scaler, logger, logger1 *slog.Logger) *gin.Engine {
	r := router
	apiV1 := r.Group("/api/v1")
	{
		scalingGroup := apiV1.Group("/scaling")
		{
			handler := NewManualScalingAPIHandler(s, logger, logger1)
			scalingGroup.POST("", handler.PostManualScaling)
		}
	}
	return r
}
