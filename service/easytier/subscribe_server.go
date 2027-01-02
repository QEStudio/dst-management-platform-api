package easytier

import (
	"context"
	"fmt"
	"io"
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

// PeerHostFrom 解析订阅下发时玩家拨入 Hub 的主机名（不走自动识别的一级，
// 自动识别由 Service.resolvePeerHost 注入）：优先 ?peer=，其次设置里的公网
// 地址（PublicHost），再次请求 Host（公网形态），最后请求 Host 原样兜底。
// 返回值可直接拼进 udp:// URI（IPv6 字面量会自动补中括号）。
// 公网地址按“只填主机不带端口”保存，解析时若带端口会被剥掉（端口恒用接入端口）。
func PeerHostFrom(queryPeer, reqHost, settingHost string) string {
	return pickPeerHost(queryPeer, reqHost, settingHost, "")
}

// pickPeerHost 拨入主机解析（纯函数）：?peer= > 设置的公网地址 > 请求 Host（公网形态）
// > 自动识别的公网出口 IP（detectedIP）> 请求 Host 原样兜底。
func pickPeerHost(queryPeer, reqHost, settingHost, detectedIP string) string {
	if peer := strings.TrimSpace(queryPeer); peer != "" {
		return bracketPeerHost(peer)
	}
	if peer := stripHostPort(settingHost); peer != "" {
		return bracketPeerHost(peer)
	}
	host := stripHostPort(reqHost)
	if host != "" && !isNonPublicHost(host) {
		return bracketPeerHost(host)
	}
	if ip := stripHostPort(detectedIP); ip != "" {
		return bracketPeerHost(ip)
	}
	return bracketPeerHost(host)
}

func bracketPeerHost(peer string) string {
	if strings.Contains(peer, ":") && !strings.HasPrefix(peer, "[") {
		return "[" + peer + "]" // IPv6 字面量进 URI 需中括号
	}
	return peer
}

// isNonPublicHost 判断主机名是否不像公网地址：localhost 或回环/私有/链路本地/未指定 IP。
// 域名（非 IP 字面量）一律视为公网形态（面板本来就用公网域名打开时，Host 即正确拨入地址）。
func isNonPublicHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified()
}

// resolvePeerHost service 侧解析：仅当会落到自动识别分支时才（阻塞地）查外网识别公网 IP，
// 其余情况零网络开销。识别结果带缓存（成功 30 分钟、失败冷却 2 分钟）。
func (s *Service) resolvePeerHost(queryPeer, reqHost, settingHost string) string {
	detectedIP := ""
	if strings.TrimSpace(queryPeer) == "" && strings.TrimSpace(settingHost) == "" {
		if host := stripHostPort(reqHost); host == "" || isNonPublicHost(host) {
			detectedIP = s.detectPublicIP(true)
		}
	}
	return pickPeerHost(queryPeer, reqHost, settingHost, detectedIP)
}

// publicIPEndpoints 公网出口 IP 查询端点（返回纯文本 IP；任一成功即可）。
var publicIPEndpoints = []string{
	"https://api.ipify.org",
	"https://api64.ipify.org",
	"https://ifconfig.me/ip",
	"https://icanhazip.com",
}

// detectPublicIP 取缓存的公网出口 IP；过期时按 blocking 决定同步识别还是后台刷新后返回旧值。
// 面板部署在 NAT 后时识别到的是出口公网 IP，接入端口需平台把同一端口映射到该 IP 才可达。
func (s *Service) detectPublicIP(blocking bool) string {
	s.pubIPMu.Lock()
	now := time.Now()
	if s.pubIP != "" && now.Before(s.pubIPUntil) {
		ip := s.pubIP
		s.pubIPMu.Unlock()
		return ip
	}
	if now.Before(s.pubIPFailUntil) {
		ip := s.pubIP
		s.pubIPMu.Unlock()
		return ip
	}
	if s.pubIPRefreshing {
		ip := s.pubIP
		s.pubIPMu.Unlock()
		if !blocking {
			return ip
		}
		for i := 0; i < 30; i++ { // 已有别人在识别：短暂等候其结果（最多约 3 秒），超时返回旧值
			time.Sleep(100 * time.Millisecond)
			s.pubIPMu.Lock()
			ip = s.pubIP
			fresh := ip != "" && time.Now().Before(s.pubIPUntil)
			s.pubIPMu.Unlock()
			if fresh {
				return ip
			}
		}
		return ip
	}
	s.pubIPRefreshing = true
	s.pubIPMu.Unlock()
	if !blocking {
		go func() { s.storePublicIP(s.fetchPublicIP()) }()
		s.pubIPMu.Lock()
		ip := s.pubIP
		s.pubIPMu.Unlock()
		return ip
	}
	ip := s.fetchPublicIP()
	s.storePublicIP(ip)
	if ip != "" {
		return ip
	}
	s.pubIPMu.Lock()
	defer s.pubIPMu.Unlock()
	return s.pubIP
}

func (s *Service) storePublicIP(ip string) {
	s.pubIPMu.Lock()
	defer s.pubIPMu.Unlock()
	s.pubIPRefreshing = false
	now := time.Now()
	if ip != "" {
		s.pubIP = ip
		s.pubIPUntil = now.Add(30 * time.Minute)
		s.pubIPFailUntil = time.Time{}
	} else {
		s.pubIPFailUntil = now.Add(2 * time.Minute)
	}
}

func (s *Service) fetchPublicIP() string {
	client := &http.Client{Timeout: 2 * time.Second}
	for _, url := range publicIPEndpoints {
		resp, err := client.Get(url) //nolint:bodyclose
		if err != nil {
			continue
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 64))
		resp.Body.Close()
		if err != nil {
			continue
		}
		if ip := net.ParseIP(strings.TrimSpace(string(body))); ip != nil {
			return ip.String()
		}
	}
	return ""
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
