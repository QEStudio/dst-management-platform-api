package easytier

import (
	"dst-management-platform-api/constant"
	"dst-management-platform-api/middleware"

	"github.com/gin-gonic/gin"
)

func (h *Handler) RegisterRoutes(r *gin.Engine) {
	v := r.Group(constant.ApiVersion)
	{
		et := v.Group("easytier")
		et.Use(middleware.TokenCheck())
		{
			// EasyTier 的查看与改动（含网络密钥下发、设备启停）只允许管理员
			et.GET("/settings", middleware.AdminOnly(), h.settingsGet)
			et.POST("/settings", middleware.AdminOnly(), h.settingsPost)
			et.GET("/status", middleware.AdminOnly(), h.statusGet)
			et.POST("/start", middleware.AdminOnly(), h.startPost)
			et.POST("/stop", middleware.AdminOnly(), h.stopPost)
			et.POST("/restart", middleware.AdminOnly(), h.restartPost)
			et.GET("/devices", middleware.AdminOnly(), h.devicesGet)
			et.POST("/devices", middleware.AdminOnly(), h.deviceCreatePost)
			et.POST("/devices/batch", middleware.AdminOnly(), h.deviceBatchCreatePost)
			et.POST("/devices/update", middleware.AdminOnly(), h.deviceUpdatePost)
			et.POST("/devices/delete", middleware.AdminOnly(), h.deviceDeletePost)
			et.POST("/devices/admin", middleware.AdminOnly(), h.deviceAdminPost)
			et.GET("/groups", middleware.AdminOnly(), h.groupsGet)
			et.POST("/groups", middleware.AdminOnly(), h.groupCreatePost)
			et.POST("/groups/update", middleware.AdminOnly(), h.groupUpdatePost)
			et.POST("/groups/delete", middleware.AdminOnly(), h.groupDeletePost)
			et.GET("/peers", middleware.AdminOnly(), h.peersGet)
			et.GET("/acl/stats", middleware.AdminOnly(), h.aclStatsGet)
			et.POST("/acl/apply", middleware.AdminOnly(), h.aclApplyPost)
			et.GET("/client_config", middleware.AdminOnly(), h.clientConfigGet)
			et.POST("/devices/subscribe", middleware.AdminOnly(), h.subscribeLinkPost)
			et.POST("/groups/subscribe", middleware.AdminOnly(), h.groupSubscribeLinkPost)
		}
		// 订阅下发：公开组（不走 TokenCheck），凭设备/组令牌拉取接入配置（ET toml / WG .conf / v2rayN 订阅）
		pub := v.Group("easytier")
		pub.GET("/subscribe/:token", h.subscribeGet)
		pub.GET("/subscribe/:token/server-info", h.serverInfoGet)
		pub.GET("/subscribe-group/:token", h.groupSubscribeGet)
		pub.GET("/subscribe-group/:token/server-info", h.groupServerInfoGet)
	}
}
