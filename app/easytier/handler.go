package easytier

import (
	"dst-management-platform-api/middleware"
	easytiersvc "dst-management-platform-api/service/easytier"
	"net"
	"strconv"
	"strings"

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

func (h *Handler) subscribeLinkPost(c *gin.Context) {
	var req easytiersvc.SubscribeRequest
	_ = c.ShouldBindJSON(&req)
	message.Respond(c, h.svc.SubscribeLink(req))
}

// subscribeGet 公开订阅下发（无登录，token 即凭证）：返回该设备的 client.toml。
// 拨入主机优先取 ?peer=，未传时用请求 Host 的主机名（玩家点链接时看到的正是面板地址）。
func (h *Handler) subscribeGet(c *gin.Context) {
	peer := strings.TrimSpace(c.Query("peer"))
	if peer == "" {
		peer = c.Request.Host
		if host, _, err := net.SplitHostPort(peer); err == nil {
			peer = host
		}
	}
	if strings.Contains(peer, ":") && !strings.HasPrefix(peer, "[") {
		peer = "[" + peer + "]" // IPv6 字面量进 URI 需中括号
	}
	toml, status := h.svc.SubscribeConfig(c.Param("token"), peer)
	if status != 200 {
		c.String(status, "订阅链接无效或已失效")
		return
	}
	c.Header("Content-Disposition", `attachment; filename="client.toml"`)
	c.Data(200, "text/plain; charset=utf-8", []byte(toml))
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
