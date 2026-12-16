package api

import (
	model "control-plane/model"
	"control-plane/routing"
	"control-plane/util"
	"log/slog"
	"net/http"

	"github.com/gin-gonic/gin"
)

// UserRoutingAPIHandler provides routing information for user file transfers
type UserRoutingAPIHandler struct {
	GM     *routing.GraphManager
	Logger *slog.Logger
}

// NewUserRoutingAPIHandler initializes the handler
func NewUserRoutingAPIHandler(gm *routing.GraphManager, logger *slog.Logger) *UserRoutingAPIHandler {
	return &UserRoutingAPIHandler{
		GM:     gm,
		Logger: logger,
	}
}

// GetUserRoute 处理 POST /api/v1/routing
func (h *UserRoutingAPIHandler) GetUserRoute(c *gin.Context) {

	pre := c.GetHeader(util.HeaderPre)
	if len(pre) <= 0 {
		pre = util.GenerateRandomLetters(5)
	}

	h.Logger.Info("GetUserRoute", slog.String("pre", pre))

	resp := model.ApiResponse{
		Code: 500,
		Msg:  "Internal server error",
		Data: nil,
	}

	// Parse header information (if present)
	filename := c.GetHeader(util.HeaderFileName)

	// Parse body JSON
	var req routing.EndPoints
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Code = 400
		resp.Msg = "Failed to parse request body: " + err.Error()
		c.JSON(http.StatusOK, resp)
		h.Logger.Warn("PostUserRoute parse body failed",
			slog.String("pre", pre), slog.Any("error", err))
		return
	}

	h.Logger.Info("UserRoute POST request", slog.String("pre", pre),
		slog.String("fileName", filename), slog.Any("endPoints", req))

	// Call GraphManager to get optimal path. GetBestPath can be modified to support client-to-server routing
	paths := h.GM.Routing(req, pre, h.Logger)

	h.Logger.Info("UserRoute POST response", slog.String("pre", pre),
		slog.Any("routing", paths))

	resp.Code = 200
	resp.Msg = "Successfully retrieved path"
	resp.Data = paths
	c.JSON(http.StatusOK, resp)
}

// InitUserRoutingRouter initializes user routing API routes
func InitUserRoutingRouter(router *gin.Engine, gm *routing.GraphManager, logger *slog.Logger) *gin.Engine {
	apiV1 := router.Group("/api/v1")
	{
		routingGroup := apiV1.Group("/routing")
		{
			handler := NewUserRoutingAPIHandler(gm, logger)
			routingGroup.POST("", handler.GetUserRoute) // POST /api/v1/routing
		}
	}
	return router
}
