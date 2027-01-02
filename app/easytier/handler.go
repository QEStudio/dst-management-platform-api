package easytier

import (
	"strconv"

	"dst-management-platform-api/middleware"
	easytiersvc "dst-management-platform-api/service/easytier"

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

func (h *Handler) deviceBatchCreatePost(c *gin.Context) {
	var req easytiersvc.DeviceBatchCreateRequest
	_ = c.ShouldBindJSON(&req)
	message.Respond(c, h.svc.DeviceBatchCreate(middleware.Actor(c), req))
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

func (h *Handler) groupSubscribeLinkPost(c *gin.Context) {
	var req easytiersvc.GroupSubscribeRequest
	_ = c.ShouldBindJSON(&req)
	message.Respond(c, h.svc.GroupSubscribeLink(req))
}

// groupSubscribeGet 组订阅公开下发（无登录，组令牌即凭证）：返回组内启用设备的
// v2rayN 订阅内容（默认 base64 的 wireguard:// 行列表，?format=plain 为逐行明文）。
func (h *Handler) groupSubscribeGet(c *gin.Context) {
	format := c.Query("format")
	text, status := h.svc.GroupSubscribeConfig(c.Param("token"), c.Query("peer"), c.Request.Host, format)
	if status != 200 {
		c.String(status, "组订阅链接无效或已失效")
		return
	}
	filename := "easytier-subscribe.txt"
	if format == "v2ray" || format == "plain" {
		filename = "v2ray-subscribe.txt"
	}
	c.Header("Content-Disposition", `attachment; filename="`+filename+`"`)
	c.Data(200, "text/plain; charset=utf-8", []byte(text))
}

// subscribeGet 公开订阅下发（无登录，token 即凭证）：默认返回该设备的 client.toml，
// ?format=wg 返回标准 WireGuard .conf（门户开启时），?format=v2ray 返回 v2rayN 订阅（base64 分享行）。
// 拨入主机由 service 解析：?peer= > 设置的公网地址 > 请求 Host（经转发拉订阅时 Host 不是公网地址，靠中间项兜底）。
func (h *Handler) subscribeGet(c *gin.Context) {
	format := c.Query("format")
	text, status := h.svc.SubscribeConfig(c.Param("token"), c.Query("peer"), c.Request.Host, format)
	if status != 200 {
		c.String(status, "订阅链接无效或已失效")
		return
	}
	filename := "client.toml"
	if format == "wg" {
		filename = "client-wg.conf"
	} else if format == "v2ray" {
		filename = "v2ray-subscribe.txt"
	} else if format == "easytier" {
		filename = "easytier-subscribe.txt"
	}
	c.Header("Content-Disposition", `attachment; filename="`+filename+`"`)
	c.Data(200, "text/plain; charset=utf-8", []byte(text))
}

// serverInfoGet 凭设备订阅令牌返回服务器侧 Hub 虚拟 IP 与本组生效端口范围（JSON），
// 供客户端编辑窗只读展示；令牌即凭证，与订阅下发同级。
func (h *Handler) serverInfoGet(c *gin.Context) {
	info, status := h.svc.ServerInfoByDeviceToken(c.Param("token"))
	if status != 200 {
		c.String(status, "订阅链接无效或已失效")
		return
	}
	c.JSON(200, info)
}

// groupServerInfoGet 组订阅令牌版（组订阅行没有设备令牌，端口按组生效范围返回）。
func (h *Handler) groupServerInfoGet(c *gin.Context) {
	info, status := h.svc.ServerInfoByGroupToken(c.Param("token"))
	if status != 200 {
		c.String(status, "订阅链接无效或已失效")
		return
	}
	c.JSON(200, info)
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
