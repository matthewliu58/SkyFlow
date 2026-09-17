package api

import (
	model "control-plane/model"
	"control-plane/storage"
	"control-plane/util"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// VmReceiveAPIHandler handles VM report data
// Responsibilities: parse report requests, validate parameters, call storage layer, return unified response
type VmReceiveAPIHandler struct {
	storage storage.Storage // Injected file storage implementation (dependency inversion, decoupling concrete storage)
	logger  *slog.Logger
	// activityVM *util.SafeMap // reserved: tracks recently reported VMs (see PostVMReceive)
}

// NewVmReceiveAPIHandler initializes the handler
// Parameter: storage layer implementation instance
// Returns: initialized handler pointer
func NewVmReceiveAPIHandler(s storage.Storage, l *slog.Logger) *VmReceiveAPIHandler {
	h := &VmReceiveAPIHandler{storage: s, logger: l}
	// h.activityVM = util.NewSafeMap() // reserved: tracks recently reported VMs
	return h
}

// PostVMReceive handles POST /api/v1/vm/receive requests
// Core: request body is ApiResponse (Data=VMReport), response body is also ApiResponse (Data=populated VMReport)
func (h *VmReceiveAPIHandler) PostVMReceive(c *gin.Context) {

	pre := util.GenerateRandomLetters(5)

	// 1. Initialize response body (default failure, to be overwritten)
	resp := model.ApiResponse{
		Code: 500,
		Msg:  "Internal server error",
		Data: nil,
	}

	// 2. Bind outer ApiResponse first
	var req model.ApiResponse
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Code = 400
		resp.Msg = "Invalid request format: not a valid ApiResponse structure - " + err.Error()
		c.JSON(http.StatusOK, resp)
		h.logger.Error(resp.Msg)
		return
	}

	// 3. Parse inner Data to VMReport
	// 3.1 Convert Data to JSON bytes first (compatible with various data types)
	reqDataBytes, err := json.Marshal(req.Data)
	if err != nil {
		resp.Code = 400
		resp.Msg = "Invalid request Data field format: cannot serialize to JSON - " + err.Error()
		c.JSON(http.StatusOK, resp)
		h.logger.Error(resp.Msg)
		return
	}
	// 3.2 Deserialize to VMReport
	var reportData model.VMReport
	if err := json.Unmarshal(reqDataBytes, &reportData); err != nil {
		resp.Code = 400
		resp.Msg = "Failed to parse Data field: not a valid VMReport structure - " + err.Error()
		c.JSON(http.StatusOK, resp)
		h.logger.Error(resp.Msg)
		return
	}

	// 4. Validate VMReport core fields
	var validateErrors []string
	if reportData.VMID == "" {
		validateErrors = append(validateErrors, "VMID cannot be empty")
	}
	if reportData.CPU.PhysicalCore < 0 {
		validateErrors = append(validateErrors, "CPU physical cores cannot be negative")
	}
	if reportData.CPU.LogicalCore < 0 {
		validateErrors = append(validateErrors, "CPU logical cores cannot be negative")
	}
	if reportData.Network.PublicIP == "" {
		validateErrors = append(validateErrors, "Public IP (public_ip) cannot be empty, use \"no-public-ip\" if unavailable")
	}
	if reportData.Memory.Total == 0 {
		validateErrors = append(validateErrors, "Total memory (total) cannot be 0")
	}

	// Return validation failure
	if len(validateErrors) > 0 {
		resp.Code = 400
		resp.Msg = "VMReport parameter validation failed: " + strings.Join(validateErrors, "; ")
		c.JSON(http.StatusOK, resp)
		h.logger.Error(resp.Msg)
		return
	}

	// 5. Fill default values for missing required fields
	if reportData.CollectTime.IsZero() {
		reportData.CollectTime = time.Now().UTC()
	}
	if reportData.ReportID == "" {
		reportData.ReportID = uuid.NewString()
	}
	if reportData.Network.PortCount < 0 {
		reportData.Network.PortCount = 0
	}

	// 6. Save data to storage layer
	if _, err := h.storage.Save(&reportData, pre); err != nil {
		resp.Code = 500
		resp.Msg = "Failed to save data: " + err.Error()
		c.JSON(http.StatusOK, resp)
		h.logger.Error(resp.Msg)
		return
	}

	// h.activityVM.Set(reportData.VMID, reportData) // reserved: track recently reported VM (last ~10s)

	// 7. Construct success response (outer ApiResponse + inner Data=populated VMReport)
	resp.Code = 200
	resp.Msg = "VM information reported successfully"
	resp.Data = reportData // Response Data returns the complete VMReport

	b, _ := json.Marshal(reportData)
	h.logger.Info(string(b))

	// 8. Return final response
	c.JSON(http.StatusOK, resp)
}

// InitVmReceiveAPIRouter initializes routes (no modification)
func InitVmReceiveAPIRouter(router *gin.Engine, s *storage.FileStorage, logger *slog.Logger) *gin.Engine {

	r := router
	// Report interface
	apiV1 := r.Group("/api/v1")
	{
		vmGroup := apiV1.Group("/vm")
		{
			handler := NewVmReceiveAPIHandler(s, logger)
			vmGroup.POST("/receive", handler.PostVMReceive)
		}
	}
	return r
}
