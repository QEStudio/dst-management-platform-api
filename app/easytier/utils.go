package easytier

import (
	"dst-management-platform-api/i18n"
	easytiersvc "dst-management-platform-api/service/easytier"
)

// message 是本模块词条表；文案数据集中在 i18n 包，这里只做包内作用域引用。
var message = i18n.Easytier

// Handler EasyTier 模块 HTTP 层，业务逻辑全部由 service 承担。
type Handler struct {
	svc *easytiersvc.Service
}

// NewHandler 创建平台模块 handler
func NewHandler(svc *easytiersvc.Service) *Handler {
	return &Handler{svc: svc}
}
