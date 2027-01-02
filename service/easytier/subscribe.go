package easytier

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"dst-management-platform-api/constant"
	"dst-management-platform-api/database/models"
	"dst-management-platform-api/easytier"
	"dst-management-platform-api/logger"
	"dst-management-platform-api/service"

	"gorm.io/gorm"
)

// 订阅链接：每台设备一个独立令牌，凭令牌即可经 GET /v3/easytier/subscribe/<token>
// 拉取本设备的 client.toml（免面板登录，token 即凭证，等同 VPN 订阅链接）。
// 令牌可轮换、设备禁用即失效；令牌不经设备列表接口外泄（模型 json:"-"）。

// SubscribeRequest 订阅链接生成入参（管理员专用）
type SubscribeRequest struct {
	DeviceID int  `json:"deviceId"`
	Reset    bool `json:"reset"` // true 时轮换出新令牌（旧链接立即失效）
}

// SubscribeLinkData 返回给面板前端的订阅信息（前端拼当前面板 origin 成完整链接）
type SubscribeLinkData struct {
	DeviceID   int    `json:"deviceId"`
	Token      string `json:"token"`
	Path       string `json:"path"`       // /v3/easytier/subscribe/<token>
	ListenPort int    `json:"listenPort"` // 同端口订阅服务的 TCP 端口（>0 时链接拼 http://主机:该端口/path），0 表示走面板主端口
	WgEnabled  bool   `json:"wgEnabled"`  // WG 门户是否开启（开时同一令牌加 ?format=wg 可拉标准 WireGuard .conf）
	WgPort     int    `json:"wgPort"`     // 门户实际 UDP 端口（未启用为 0）
}

// SubscribeLink 生成（或轮换）设备订阅令牌并返回订阅路径
func (s *Service) SubscribeLink(req SubscribeRequest) service.Result {
	device, err := s.deviceDao.GetByID(req.DeviceID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return service.Fail(constant.CodeEasytierDeviceNotFound)
		}
		logger.Logger.Errorf("读取接入设备失败, err: %v", err)
		return service.Fail(constant.CodeEasytierDBError)
	}
	if !device.Enabled {
		// 已吊销（禁用）的设备订阅链接一律不发：令牌能生成也要在下发时 403,
		// 在生成口先拦下避免管理员误传一把必然失效的链接
		return service.FailF(constant.CodeEasytierBadRequest, "设备已禁用，该设备的订阅链接已吊销，请先启用设备")
	}
	token := device.SubscribeToken
	if token == "" || req.Reset {
		token, err = s.newSubscribeToken()
		if err != nil {
			logger.Logger.Errorf("生成订阅令牌失败, err: %v", err)
			return service.Fail(constant.CodeEasytierDBError)
		}
		if err := s.deviceDao.SetSubscribeToken(device.ID, token); err != nil {
			logger.Logger.Errorf("保存订阅令牌失败, err: %v", err)
			return service.Fail(constant.CodeEasytierDBError)
		}
	}
	data := SubscribeLinkData{
		DeviceID:   device.ID,
		Token:      token,
		Path:       "/v3/easytier/subscribe/" + token,
		ListenPort: s.SubscribePort(),
	}
	if setting, _, ok := s.loadSetting(); ok {
		data.WgEnabled = setting.WgEnabled
		data.WgPort = wgPortOf(setting)
	}
	return service.Msg("easytier subscribe link", data)
}

// newSubscribeToken 生成 32 字节随机令牌（64 位十六进制）并查重
func (s *Service) newSubscribeToken() (string, error) {
	for range 5 {
		raw := make([]byte, 32)
		if _, err := rand.Read(raw); err != nil {
			return "", err
		}
		token := hex.EncodeToString(raw)
		if _, err := s.deviceDao.GetBySubscribeToken(token); errors.Is(err, gorm.ErrRecordNotFound) {
			return token, nil
		} else if err != nil {
			return "", err
		}
	}
	return "", fmt.Errorf("连续多次生成重复订阅令牌")
}

// SubscribeConfig 按令牌下发设备接入配置（公开接口，无登录）：
// format=easytier 下发 easytier:// 订阅行（base64），format=wg 下发标准 WireGuard .conf
// （门户未开启时 403），format=v2ray 下发 v2rayN 订阅行，其余一律下发 easytier client.toml。
// queryPeer/reqHost 为玩家拨入 Hub 主机的两个来源（?peer= 参数与请求 Host），service 内按 ?peer= > 设置的公网地址 > Host 解析。
// 返回的第二个值是 HTTP 状态：404 令牌不存在、403 设备已禁用/门户未开启、500 服务端问题。
// deviceServerInfo 返回设备所属组生效的 TCP/UDP 端口范围与 Hub 虚拟 IP，
// 随订阅 URI 下发（&hub=&tcp=&udp=）供客户端编辑窗只读展示「服务器支持访问哪些端口」。
func (s *Service) deviceServerInfo(setting *models.EasytierSetting, isAdmin bool, group string) (string, string, string) {
	allGroups, _ := s.loadGroups(setting)
	cfg := easytier.Config{
		Settings: easytier.Settings{
			ListenPort: setting.ListenPort, RpcPortal: setting.RpcPortal,
			WgEnabled: setting.WgEnabled, WgPort: setting.WgPort,
		},
		MgmtPort: s.mgmtPort,
		Groups:   allGroups,
	}
	effTCP, effUDP := cfg.EffectiveGroupPorts(easytier.EffectiveGroupOf(easytier.Device{IsAdmin: isAdmin, Group: group}))
	return setting.VirtualIP, easytier.PortsString(effTCP), easytier.PortsString(effUDP)
}

// ServerPortsInfo 服务器侧实时信息：Hub 虚拟 IP + 设备所属组生效端口范围。
// 客户端编辑窗打开时凭订阅令牌现拉现显（不信任节点本地存的订阅副本）。
type ServerPortsInfo struct {
	HubVirtualIP string         `json:"hubVirtualIp"`
	TCPPorts     string         `json:"tcpPorts"`
	UDPPorts     string         `json:"udpPorts"`
	Group        string         `json:"group"`
	Services     []ServerService `json:"services"` // 服务端单独标记的已有服务端口列表
}

// ServerService 服务器上由服务端标记的一个对外服务端口（地址为 Hub 虚拟 IP）。
type ServerService struct {
	Proto   string `json:"proto"`
	Port    string `json:"port"`
	Name    string `json:"name"`
	Address string `json:"address"`
}

// buildServerServices 汇总服务器已有服务（面板/EasyTier Hub/WireGuard/各 DST 房间世界端口），
// 全部以 Hub 虚拟 IP 地址给出；房间端口不存在于数据库或为 0 跳过。
func (s *Service) buildServerServices(setting *models.EasytierSetting) []ServerService {
	hubIP := setting.VirtualIP
	services := []ServerService{}
	addr := func(port int) string { return fmt.Sprintf("%s:%d", hubIP, port) }
	if setting.ListenPort > 0 {
		services = append(services,
			ServerService{Proto: "TCP", Port: strconv.Itoa(setting.ListenPort), Name: "DMP 面板 / EasyTier Hub", Address: addr(setting.ListenPort)},
			ServerService{Proto: "UDP", Port: strconv.Itoa(setting.ListenPort), Name: "EasyTier Hub", Address: addr(setting.ListenPort)},
		)
	}
	if setting.WgEnabled && setting.WgPort > 0 {
		services = append(services, ServerService{Proto: "UDP", Port: strconv.Itoa(setting.WgPort), Name: "WireGuard", Address: addr(setting.WgPort)})
	}
	if s.roomDao != nil && s.worldDao != nil {
		if rooms, err := s.roomDao.ListRooms(nil, "", 1, 10000); err == nil && rooms != nil {
			for _, room := range rooms.Data {
				worlds, werr := s.worldDao.GetWorldsByRoomID(room.ID)
				if werr != nil || worlds == nil {
					continue
				}
				for i, w := range *worlds {
					worldName := w.WorldName
					if worldName == "" {
						worldName = fmt.Sprintf("世界%d", i+1)
					}
					base := room.GameName + "·" + worldName
					if w.ServerPort > 0 {
						services = append(services, ServerService{Proto: "UDP", Port: strconv.Itoa(w.ServerPort), Name: base + " 游戏", Address: addr(w.ServerPort)})
					}
					if w.MasterServerPort > 0 {
						services = append(services, ServerService{Proto: "TCP", Port: strconv.Itoa(w.MasterServerPort), Name: base + " 主连接", Address: addr(w.MasterServerPort)})
					}
					if w.AuthenticationPort > 0 {
						services = append(services, ServerService{Proto: "UDP", Port: strconv.Itoa(w.AuthenticationPort), Name: base + " 认证", Address: addr(w.AuthenticationPort)})
					}
				}
			}
		}
	}
	return services
}

// ServerInfoByDeviceToken 设备令牌换服务器端口信息；403=设备已禁用，404=令牌无效。
func (s *Service) ServerInfoByDeviceToken(token string) (*ServerPortsInfo, int) {
	device, err := s.deviceDao.GetBySubscribeToken(token)
	if err != nil {
		return nil, 404
	}
	if !device.Enabled {
		return nil, 403
	}
	setting, _, ok := s.loadSetting()
	if !ok {
		return nil, 500
	}
	hubIP, tcpPorts, udpPorts := s.deviceServerInfo(setting, device.IsAdmin, device.Group)
	return &ServerPortsInfo{
		HubVirtualIP: hubIP,
		TCPPorts:     tcpPorts,
		UDPPorts:     udpPorts,
		Group:        easytier.EffectiveGroupOf(easytier.Device{IsAdmin: device.IsAdmin, Group: device.Group}),
		Services:     s.buildServerServices(setting),
	}, 200
}

// ServerInfoByGroupToken 组令牌换该组生效端口信息（组订阅的客户端节点没有设备令牌）。
func (s *Service) ServerInfoByGroupToken(token string) (*ServerPortsInfo, int) {
	group, err := s.groupDao.GetBySubscribeToken(token)
	if err != nil {
		return nil, 404
	}
	setting, _, ok := s.loadSetting()
	if !ok {
		return nil, 500
	}
	hubIP, tcpPorts, udpPorts := s.deviceServerInfo(setting, false, group.Name)
	return &ServerPortsInfo{
		HubVirtualIP: hubIP,
		TCPPorts:     tcpPorts,
		UDPPorts:     udpPorts,
		Group:        easytier.EffectiveGroupOf(easytier.Device{Group: group.Name}),
		Services:     s.buildServerServices(setting),
	}, 200
}

func (s *Service) SubscribeConfig(token, queryPeer, reqHost, format string) (string, int) {
	device, err := s.deviceDao.GetBySubscribeToken(token)
	if err != nil {
		return "", 404
	}
	if !device.Enabled {
		return "", 403
	}
	setting, _, ok := s.loadSetting()
	if !ok {
		return "", 500
	}
	peerHost := s.resolvePeerHost(queryPeer, reqHost, setting.PublicHost)
	// 每台设备下发自己的接入密钥（不是全网共享密钥）：吊销/轮换单台设备不影响其他订阅行
	secret, err := s.ensureDeviceSecret(device)
	if err != nil {
		logger.Logger.Errorf("订阅下发读取设备密钥失败, err: %v", err)
		return "", 500
	}
	subnet, err := subnetOfSetting(setting)
	if err != nil {
		return "", 500
	}
	prefix := subnet[strings.LastIndex(subnet, "/")+1:]
	if format == "easytier" {
		// EasyTier 专用客户端（v2rayE）订阅格式：base64 编码的一行 easytier:// 分享 URI
		hubIP, tcpPorts, udpPorts := s.deviceServerInfo(setting, device.IsAdmin, device.Group)
		uri := easytier.RenderEasytierShareURIEx2(secret, peerHost, setting.ListenPort, setting.NetworkName, device.VirtualIP+"/"+prefix, device.Name, device.Name, easytier.EffectiveGroupOf(easytier.Device{IsAdmin: device.IsAdmin, Group: device.Group}) == easytier.GroupProxy, hubIP, tcpPorts, udpPorts)
		return base64.StdEncoding.EncodeToString([]byte(uri + "\n")), 200
	}
	if format == "v2ray" {
		// v2rayN 订阅格式：base64 编码的 wireguard:// 分享行（单行即本设备一条服务器）
		if !setting.WgEnabled {
			return "", 403
		}
		uri, err := s.renderWgShareURIForDevice(device, setting, peerHost, device.Name)
		if err != nil {
			logger.Logger.Errorf("渲染 WireGuard 分享行失败, err: %v", err)
			return "", 500
		}
		return base64.StdEncoding.EncodeToString([]byte(uri + "\n")), 200
	}
	if format == "wg" {
		if !setting.WgEnabled {
			return "", 403
		}
		wgKey, err := s.mgr.EnsureWgKey()
		if err != nil {
			logger.Logger.Errorf("订阅下发读取 WireGuard 门户私钥失败, err: %v", err)
			return "", 500
		}
		view := easytier.Device{ID: device.ID, Name: device.Name, VirtualIP: device.VirtualIP, IsAdmin: device.IsAdmin, Group: device.Group, Enabled: device.Enabled}
		text, err := easytier.RenderWgClientConfig(device.Name, easytier.WgClientName(view), device.VirtualIP+"/"+prefix, wgKey, setting.VirtualIP, peerHost, wgPortOf(setting))
		if err != nil {
			logger.Logger.Errorf("渲染 WireGuard 客户端配置失败, err: %v", err)
			return "", 500
		}
		return text, 200
	}
	peerURI := fmt.Sprintf("udp://%s:%d", peerHost, setting.ListenPort)
	return easytier.RenderClientTomlEx(device.Name, device.VirtualIP+"/"+prefix, setting.NetworkName, secret, peerURI, easytier.EffectiveGroupOf(easytier.Device{IsAdmin: device.IsAdmin, Group: device.Group}) == easytier.GroupProxy), 200
}

// renderWgShareURIForDevice 渲染一台设备的 wireguard:// 分享行（v2rayN 订阅行）。
func (s *Service) renderWgShareURIForDevice(device *models.EasytierDevice, setting *models.EasytierSetting, peerHost, remark string) (string, error) {
	wgKey, err := s.mgr.EnsureWgKey()
	if err != nil {
		return "", err
	}
	pub, err := easytier.WgServerPublicKey(wgKey)
	if err != nil {
		return "", err
	}
	subnet, err := subnetOfSetting(setting)
	if err != nil {
		return "", err
	}
	prefix := subnet[strings.LastIndex(subnet, "/")+1:]
	view := easytier.Device{ID: device.ID, Name: device.Name, VirtualIP: device.VirtualIP, IsAdmin: device.IsAdmin, Group: device.Group, Enabled: device.Enabled}
	priv, err := easytier.WgClientPrivateKeyB64(wgKey, easytier.WgClientName(view))
	if err != nil {
		return "", err
	}
	return easytier.RenderWgShareURI(priv, pub, peerHost, device.VirtualIP+"/"+prefix, remark, wgPortOf(setting)), nil
}

// GroupSubscribeRequest 组订阅链接生成入参（管理员专用）
type GroupSubscribeRequest struct {
	Group string `json:"group"`
	Reset bool   `json:"reset"` // true 时轮换出新令牌（旧链接立即失效）
}

// GroupSubscribeLinkData 组订阅信息（前端拼当前面板 origin 或同端口订阅服务成完整链接）
type GroupSubscribeLinkData struct {
	Group       string `json:"group"`
	Token       string `json:"token"`
	Path        string `json:"path"` // /v3/easytier/subscribe-group/<token>
	ListenPort  int    `json:"listenPort"`
	WgEnabled   bool   `json:"wgEnabled"`
	WgPort      int    `json:"wgPort"`
	DeviceCount int    `json:"deviceCount"` // 组内已启用设备数（订阅下发的行数）
}

// GroupSubscribeLink 生成（或轮换）网络组订阅令牌并返回订阅路径。
// 组订阅是组级凭证：下发组内每台启用设备的客户端私钥，只应发给组内可信成员。
func (s *Service) GroupSubscribeLink(req GroupSubscribeRequest) service.Result {
	name := easytier.NormalizeGroup(req.Group)
	group, err := s.groupDao.GetByName(name)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return service.Fail(constant.CodeEasytierGroupNotFound)
		}
		logger.Logger.Errorf("读取网络组失败, err: %v", err)
		return service.Fail(constant.CodeEasytierDBError)
	}
	token := group.SubscribeToken
	if token == "" || req.Reset {
		token, err = s.newGroupSubscribeToken()
		if err != nil {
			logger.Logger.Errorf("生成组订阅令牌失败, err: %v", err)
			return service.Fail(constant.CodeEasytierDBError)
		}
		if err := s.groupDao.SetSubscribeToken(group.ID, token); err != nil {
			logger.Logger.Errorf("保存组订阅令牌失败, err: %v", err)
			return service.Fail(constant.CodeEasytierDBError)
		}
	}
	data := GroupSubscribeLinkData{
		Group:      group.Name,
		Token:      token,
		Path:       "/v3/easytier/subscribe-group/" + token,
		ListenPort: s.SubscribePort(),
	}
	if setting, _, ok := s.loadSetting(); ok {
		data.WgEnabled = setting.WgEnabled
		data.WgPort = wgPortOf(setting)
	}
	if devices, err := s.deviceDao.List(); err == nil {
		for i := range devices {
			d := easytier.Device{IsAdmin: devices[i].IsAdmin, Group: devices[i].Group}
			if devices[i].Enabled && easytier.EffectiveGroupOf(d) == group.Name {
				data.DeviceCount++
			}
		}
	}
	return service.Msg("easytier group subscribe link", data)
}

// newGroupSubscribeToken 生成组订阅令牌并与组表查重
func (s *Service) newGroupSubscribeToken() (string, error) {
	for range 5 {
		raw := make([]byte, 32)
		if _, err := rand.Read(raw); err != nil {
			return "", err
		}
		token := hex.EncodeToString(raw)
		if _, err := s.groupDao.GetBySubscribeToken(token); errors.Is(err, gorm.ErrRecordNotFound) {
			return token, nil
		} else if err != nil {
			return "", err
		}
	}
	return "", fmt.Errorf("连续多次生成重复组订阅令牌")
}

// GroupSubscribeConfig 按组令牌下发组订阅内容（公开接口，无登录）：
// 默认（及 format=easytier）下发本组 EasyTier 客户端订阅：组内每台启用设备一行
// easytier://，整体 base64 编码；format=v2ray 下发 wireguard:// 行订阅（门户未开启 403），
// format=plain 返回 wireguard:// 逐行明文。令牌无效/组内无启用设备 404。
func (s *Service) GroupSubscribeConfig(token, queryPeer, reqHost, format string) (string, int) {
	group, err := s.groupDao.GetBySubscribeToken(token)
	if err != nil {
		return "", 404
	}
	setting, _, ok := s.loadSetting()
	if !ok {
		return "", 500
	}
	peerHost := s.resolvePeerHost(queryPeer, reqHost, setting.PublicHost)
	wgMode := format == "v2ray" || format == "plain"
	if wgMode && !setting.WgEnabled {
		return "", 403
	}
	devices, err := s.deviceDao.List()
	if err != nil {
		logger.Logger.Errorf("组订阅下发读取设备失败, err: %v", err)
		return "", 500
	}
	lines := []string{}
	for i := range devices {
		d := devices[i]
		view := easytier.Device{IsAdmin: d.IsAdmin, Group: d.Group}
		if !d.Enabled || easytier.EffectiveGroupOf(view) != group.Name {
			continue
		}
		remark := d.Name + "@" + group.Name
		var uri string
		if wgMode {
			uri, err = s.renderWgShareURIForDevice(&d, setting, peerHost, remark)
		} else {
			subnet, serr := subnetOfSetting(setting)
			if serr != nil {
				return "", 500
			}
			prefix := subnet[strings.LastIndex(subnet, "/")+1:]
			// 组订阅每行仍是该设备自己的密钥：组令牌泄露最多拿到组内设备各自的密钥，
			// 单台轮换/吊销不影响其余行继续使用
			devSecret, serr := s.ensureDeviceSecret(&d)
			if serr != nil {
				logger.Logger.Errorf("组订阅下发读取设备密钥失败, err: %v", serr)
				return "", 500
			}
			hubIP, tcpPorts, udpPorts := s.deviceServerInfo(setting, d.IsAdmin, d.Group)
			uri = easytier.RenderEasytierShareURIEx2(devSecret, peerHost, setting.ListenPort, setting.NetworkName, d.VirtualIP+"/"+prefix, d.Name, remark, easytier.EffectiveGroupOf(easytier.Device{IsAdmin: d.IsAdmin, Group: d.Group}) == easytier.GroupProxy, hubIP, tcpPorts, udpPorts)
			err = nil
		}
		if err != nil {
			logger.Logger.Errorf("渲染组订阅分享行失败, err: %v", err)
			return "", 500
		}
		lines = append(lines, uri)
	}
	if len(lines) == 0 {
		return "", 404
	}
	joined := strings.Join(lines, "\n") + "\n"
	if format == "plain" {
		// 仅 wireguard:// 明文模式（wgMode 时 format 才会是 plain）
		return joined, 200
	}
	return base64.StdEncoding.EncodeToString([]byte(joined)), 200
}
