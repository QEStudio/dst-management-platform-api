package easytier

import (
	"dst-management-platform-api/middleware"
	easytiersvc "dst-management-platform-api/service/easytier"
	"strconv"

	"github.com/gin-gonic/gin"
)

func (h *Handler) settingsGet(c *gin.Context) {
	message.Respond(c, h.svc.SettingsGet())
}

func (h *Handler) settingsPost(c *gin.Context) {
	var req easytiersvc.SettingsRequest
	_ = c.ShouldBindJSON(&req) // 绑定失败时以零值请求进 service，由其参数校验统一回报
	message.Respond(c, h.svc.SettingsUpdate(middleware.Actor(c), req))
}

func (h *Handler) statusGet(c *gin.Context) {
	message.Respond(c, h.svc.Status())
}

func (h *Handler) startPost(c *gin.Context) {
	message.Respond(c, h.svc.Start(middleware.Actor(c)))
}

func (h *Handler) stopPost(c *gin.Context) {
	message.Respond(c, h.svc.Stop(middleware.Actor(c)))
}

func (h *Handler) restartPost(c *gin.Context) {
	message.Respond(c, h.svc.Restart(middleware.Actor(c)))
}

func (h *Handler) devicesGet(c *gin.Context) {
	message.Respond(c, h.svc.DevicesList())
}

func (h *Handler) deviceCreatePost(c *gin.Context) {
	var req easytiersvc.DeviceCreateRequest
	_ = c.ShouldBindJSON(&req)
	message.Respond(c, h.svc.DeviceCreate(middleware.Actor(c), req))
}

func (h *Handler) deviceUpdatePost(c *gin.Context) {
	var req easytiersvc.DeviceUpdateRequest
	_ = c.ShouldBindJSON(&req)
	message.Respond(c, h.svc.DeviceUpdate(middleware.Actor(c), req))
}

func (h *Handler) deviceDeletePost(c *gin.Context) {
	var req easytiersvc.DeviceIDRequest
	_ = c.ShouldBindJSON(&req)
	message.Respond(c, h.svc.DeviceDelete(middleware.Actor(c), req))
}

func (h *Handler) deviceAdminPost(c *gin.Context) {
	var req easytiersvc.DeviceIDRequest
	_ = c.ShouldBindJSON(&req)
	message.Respond(c, h.svc.DeviceTransferAdmin(middleware.Actor(c), req))
}

func (h *Handler) peersGet(c *gin.Context) {
	message.Respond(c, h.svc.Peers(middleware.Actor(c)))
}

func (h *Handler) aclStatsGet(c *gin.Context) {
	message.Respond(c, h.svc.ACLStats(middleware.Actor(c)))
}

func (h *Handler) aclApplyPost(c *gin.Context) {
	message.Respond(c, h.svc.ApplyACL(middleware.Actor(c)))
}

func (h *Handler) clientConfigGet(c *gin.Context) {
	deviceID, _ := strconv.Atoi(c.Query("deviceId"))
	message.Respond(c, h.svc.ClientConfig(deviceID))
}

func (h *Handler) groupsGet(c *gin.Context) {
	message.Respond(c, h.svc.GroupsList())
}

func (h *Handler) groupCreatePost(c *gin.Context) {
	var req easytiersvc.GroupCreateRequest
	_ = c.ShouldBindJSON(&req)
	message.Respond(c, h.svc.GroupCreate(middleware.Actor(c), req))
}

func (h *Handler) groupUpdatePost(c *gin.Context) {
	var req easytiersvc.GroupUpdateRequest
	_ = c.ShouldBindJSON(&req)
	message.Respond(c, h.svc.GroupUpdate(middleware.Actor(c), req))
}

func (h *Handler) groupDeletePost(c *gin.Context) {
	var req easytiersvc.GroupByNameRequest
	_ = c.ShouldBindJSON(&req)
	message.Respond(c, h.svc.GroupDelete(middleware.Actor(c), req))
}
