package easytier

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	"dst-management-platform-api/constant"
	"dst-management-platform-api/logger"
)

// 同端口订阅服务：玩家还没入网时够不着隧道内的服务，订阅配置必须在入网前就能拉到。
// UDP（隧道通讯）与 TCP（HTTP）是两个独立的套接字、端口号互不冲突，于是面板在
// 与 Hub 接入端口相同的号码上另起一个 TCP 监听，但它只服务订阅下发这一个路由：
// 对公网只需转发这一个端口号（TCP+UDP），面板 HTTP 端口可以只留在内网。
// 接入端口与面板端口同号时（默认 SERVER_PORT 派生）由面板主服务直接下发，不另起监听。

// PeerHostFrom 解析订阅下发时玩家拨入 Hub 的主机名：优先 ?peer=，其次设置里的
// 公网地址（PublicHost，玩家经内网/转发拉订阅时请求 Host 不是公网地址），最后取
// 请求 Host 的主机名。返回值可直接拼进 udp:// URI（IPv6 字面量会自动补中括号）。
// 公网地址按“只填主机不带端口”保存，解析时若带端口会被剥掉（端口恒用接入端口）。
func PeerHostFrom(queryPeer, reqHost, settingHost string) string {
	peer := strings.TrimSpace(queryPeer)
	if peer == "" {
		peer = stripHostPort(settingHost)
	}
	if peer == "" {
		peer = stripHostPort(reqHost)
	}
	if strings.Contains(peer, ":") && !strings.HasPrefix(peer, "[") {
		peer = "[" + peer + "]" // IPv6 字面量进 URI 需中括号
	}
	return peer
}

// stripHostPort 去掉 host:port 的端口部分；裸 IPv6 / 已带中括号的按字面量返回（去括号，出口统一补）
func stripHostPort(host string) string {
	host = strings.TrimSpace(host)
	if h, _, err := net.SplitHostPort(host); err == nil {
		return h
	}
	return strings.Trim(host, "[]")
}

// SubscribePort 同端口订阅服务当前监听的 TCP 端口；0 表示走面板主端口（同号或未启用）。
func (s *Service) SubscribePort() int {
	s.subMu.Lock()
	defer s.subMu.Unlock()
	return s.subPort
}

// syncSubscribeServer 按当前设置同步同端口订阅服务：启用组网且接入端口不等于面板
// 端口时在接入端口号的 TCP 上监听；其余情况不另起监听。监听失败只记 Warn 不阻断。
// 由 Autostart 与设置保存后调用，与 easytier-core 进程的启停相互独立。
func (s *Service) syncSubscribeServer() {
	rawSetting, err := s.settingDao.Get()
	if err != nil {
		logger.Logger.Warnf("同端口订阅服务读取设置失败: %v", err)
		return
	}
	setting := applyListenPortMode(rawSetting)
	target := 0
	if setting.Enabled && setting.ListenPort > 0 && setting.ListenPort != s.mgmtPort {
		target = setting.ListenPort
	}
	s.subMu.Lock()
	defer s.subMu.Unlock()
	if s.subPort == target {
		return
	}
	if s.subSrv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = s.subSrv.Shutdown(ctx)
		cancel()
		s.subSrv = nil
	}
	s.subPort = 0
	if target == 0 {
		return
	}
	listener, err := net.Listen("tcp", fmt.Sprintf(":%d", target))
	if err != nil {
		logger.Logger.Warnf("EasyTier 同端口订阅服务监听 TCP :%d 失败（订阅链接改走面板端口）: %v", target, err)
		return
	}
	srv := &http.Server{Handler: http.HandlerFunc(s.serveSubscribe)}
	s.subSrv = srv
	s.subPort = target
	go func() {
		if err := srv.Serve(listener); err != nil && err != http.ErrServerClosed {
			logger.Logger.Warnf("EasyTier 同端口订阅服务退出: %v", err)
		}
	}()
	logger.Logger.Infof("EasyTier 同端口订阅服务已启动: tcp://0.0.0.0:%d（仅下发订阅配置）", target)
}

// stopSubscribeServer 关掉同端口订阅服务（面板退出时调用）
func (s *Service) stopSubscribeServer() {
	s.subMu.Lock()
	defer s.subMu.Unlock()
	if s.subSrv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = s.subSrv.Shutdown(ctx)
		cancel()
		s.subSrv = nil
	}
	s.subPort = 0
}

// serveSubscribe 同端口订阅服务的路由：GET /v3/easytier/subscribe/<token> 下发设备接入配置
// （默认 client.toml，?format=wg 为 WG .conf，?format=v2ray 为 v2rayN 订阅），
// GET /v3/easytier/subscribe-group/<token> 下发组订阅（v2rayN 多行订阅）；其余一律 404
func (s *Service) serveSubscribe(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.NotFound(w, r)
		return
	}
	base := "/" + constant.ApiVersion + "/easytier/"
	queryPeer := r.URL.Query().Get("peer")
	format := r.URL.Query().Get("format")
	var text string
	var status int
	filename := "client.toml"
	switch {
	case strings.HasPrefix(r.URL.Path, base+"subscribe-group/"):
		token := strings.TrimPrefix(r.URL.Path, base+"subscribe-group/")
		if token == "" || strings.Contains(token, "/") {
			http.NotFound(w, r)
			return
		}
		text, status = s.GroupSubscribeConfig(token, queryPeer, r.Host, format)
		filename = "easytier-subscribe.txt"
		if format == "v2ray" || format == "plain" {
			filename = "v2ray-subscribe.txt"
		}
	case strings.HasPrefix(r.URL.Path, base+"subscribe/"):
		token := strings.TrimPrefix(r.URL.Path, base+"subscribe/")
		if token == "" || strings.Contains(token, "/") {
			http.NotFound(w, r)
			return
		}
		text, status = s.SubscribeConfig(token, queryPeer, r.Host, format)
		if format == "wg" {
			filename = "client-wg.conf"
		} else if format == "v2ray" {
			filename = "v2ray-subscribe.txt"
		} else if format == "easytier" {
			filename = "easytier-subscribe.txt"
		}
	default:
		http.NotFound(w, r)
		return
	}
	if status != 200 {
		http.Error(w, "订阅链接无效或已失效", status)
		return
	}
	w.Header().Set("Content-Disposition", `attachment; filename="`+filename+`"`)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte(text))
}
