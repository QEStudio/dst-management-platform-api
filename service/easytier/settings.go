package easytier

import (
	"fmt"
	"os"
	"strings"

	"dst-management-platform-api/constant"
	"dst-management-platform-api/database/models"
	"dst-management-platform-api/easytier"
	"dst-management-platform-api/logger"
	"dst-management-platform-api/service"
)

// SettingsRequest 设置更新入参（字符串端口列表，沿用 server/start.sh 的 ET_TCP_PORTS 形式）。
// TCPPorts/UDPPorts/AdminTCPPorts/AdminUDPPorts 是内置网络组端口的历史镜像列（组表为
// 当前真相）：非空才更新对应内置组，留空保持不变（新版前端的组端口在网络组弹窗里改，
// 不再经本接口下发；保留字段兼容旧版前端整表提交）。
// NetworkSecret 非空才改（只写不回读）：改网络密码会让已接入客户端失效，须同步更新客户端。
type SettingsRequest struct {
	Enabled    bool `json:"enabled"`
	ListenPort int  `json:"listenPort"`
	// ListenPortMode 接入端口模式：env=自动跟随环境变量 SERVER_PORT，manual=手动指定（以 ListenPort 为准）；空=保持原模式
	ListenPortMode string `json:"listenPortMode"`
	VirtualIP      string `json:"virtualIP"`
	// VirtualPrefixLen 虚拟网段前缀长度（24≈253 台 / 20≈4094 台 / 16≈6.5 万台）；0 表示保持库内原值
	VirtualPrefixLen int    `json:"virtualPrefixLen"`
	NetworkName      string `json:"networkName"`
	NetworkSecret    string `json:"networkSecret"`
	TCPPorts         string `json:"tcpPorts"`      // 默认网络组 TCP
	UDPPorts         string `json:"udpPorts"`      // 默认网络组 UDP
	AdminTCPPorts    string `json:"adminTcpPorts"` // 管理员网络组 TCP
	AdminUDPPorts    string `json:"adminUdpPorts"` // 管理员网络组 UDP
	CorePath         string `json:"corePath"`
	RpcPortal        string `json:"rpcPortal"`
	// PublicHost 订阅下发拨入公网地址（IP/域名，不带端口）；空字符串=清空（回落到请求 Host 解析）
	PublicHost string `json:"publicHost"`
	// WireGuard 门户（可选，默认关）：WgPort=0 表示接入端口+1。服务端私钥不经此接口保存（只存运行时 .wgkey）
	WgEnabled bool `json:"wgEnabled"`
	WgPort    int  `json:"wgPort"`
}

// SettingsView 设置展示模型：落库字段 + 渲染后的有效值（雕刻后端口、无 TUN 强制说明、二进制探测结果）
type SettingsView struct {
	models.EasytierSetting
	VirtualSubnet          string `json:"virtualSubnet"`
	VirtualCapacity        int    `json:"virtualCapacity"` // 当前虚拟网段可分配的设备地址数（按前缀长度）
	NoTun                  bool   `json:"noTun"`           // 恒为 true，前端只能展示不能改
	MgmtPort               int    `json:"mgmtPort"`
	EffectiveTCPPorts      string `json:"effectiveTcpPorts"` // 默认网络组：管理口已雕刻后的列表
	EffectiveUDPPorts      string `json:"effectiveUdpPorts"`
	EffectiveAdminTCPPorts string `json:"effectiveAdminTcpPorts"` // 管理员网络组：管理口已雕刻后的列表
	EffectiveAdminUDPPorts string `json:"effectiveAdminUdpPorts"`
	CorePathResolved       string `json:"corePathResolved"`
	CliPathResolved        string `json:"cliPathResolved"`
	CoreFound              bool   `json:"coreFound"`
	HasSecret              bool   `json:"hasSecret"`
	RuntimeDir             string `json:"runtimeDir"`
	AdminJoinFile          string `json:"adminJoinFile"`        // 管理员接入信息文件（数据目录 easytier/admin-join.txt）
	ListenPortEnvDefault   int    `json:"listenPortEnvDefault"` // 环境 SERVER_PORT 派生的初值（面板里存过的 listenPort 优先于它）
	ServerPortEnv          int    `json:"serverPortEnv"`        // 当前进程环境变量 SERVER_PORT 的值（未设置/不合法为 0），自动模式以它为准
	DetectedPublicIP       string `json:"detectedPublicIP"`     // 自动识别的公网出口 IP（公网地址未设置且请求 Host 非公网时的兜底；识别中/失败为空）
	EffectiveWgPort        int    `json:"effectiveWgPort"`      // 门户实际监听 UDP 端口（未启用为 0；存的 wgPort=0 时为 listenPort+1）
}

func (s *Service) toView(setting *models.EasytierSetting) SettingsView {
	view := SettingsView{EasytierSetting: *setting, NoTun: true, MgmtPort: s.mgmtPort, RuntimeDir: s.mgr.RuntimeDir(), AdminJoinFile: s.mgr.AdminJoinFile(), ListenPortEnvDefault: easytier.DefaultListenPortFromEnv(), ServerPortEnv: easytier.ListenPortFromEnv(), EffectiveWgPort: wgPortOf(setting), DetectedPublicIP: s.detectPublicIP(false)}
	if subnet, err := subnetOfSetting(setting); err == nil {
		view.VirtualSubnet = subnet
		view.VirtualCapacity = easytier.AddressCapacity(setting.VirtualPrefixLen)
	}
	if tcpPorts, err := easytier.ParsePorts(setting.TCPPorts); err == nil {
		if udpPorts, err := easytier.ParsePorts(setting.UDPPorts); err == nil {
			adminTCP, aErr := easytier.ParsePorts(firstNonEmpty(setting.AdminTCPPorts, setting.TCPPorts))
			adminUDP, aErr2 := easytier.ParsePorts(firstNonEmpty(setting.AdminUDPPorts, setting.UDPPorts))
			if aErr == nil && aErr2 == nil {
				cfg := easytier.Config{Settings: easytier.Settings{TCPPorts: tcpPorts, UDPPorts: udpPorts, AdminTCPPorts: adminTCP, AdminUDPPorts: adminUDP}, MgmtPort: s.mgmtPort}
				effTCP, effUDP := cfg.EffectivePorts()
				view.EffectiveTCPPorts = easytier.PortsString(effTCP)
				view.EffectiveUDPPorts = easytier.PortsString(effUDP)
				effAdminTCP, effAdminUDP := cfg.EffectiveAdminPorts()
				view.EffectiveAdminTCPPorts = easytier.PortsString(effAdminTCP)
				view.EffectiveAdminUDPPorts = easytier.PortsString(effAdminUDP)
			}
		}
	}
	if core, cli, err := s.mgr.ResolveBinaries(setting.CorePath); err == nil {
		view.CorePathResolved = core
		view.CliPathResolved = cli
		view.CoreFound = true
	}
	if _, err := os.Stat(s.mgr.SecretFile()); err == nil {
		view.HasSecret = true
	}
	return view
}

// SettingsGet 查询 EasyTier 设置
func (s *Service) SettingsGet() service.Result {
	setting, res, ok := s.loadSetting()
	if !ok {
		return res
	}
	return service.Success(s.toView(setting))
}

// SettingsUpdate 保存设置并按影响范围生效：
// 换接入端口/虚拟IP/网络名/核心路径/RPC 口走重启核心；仅改放行端口走 ACL 热更新。
func (s *Service) SettingsUpdate(actor service.Actor, req SettingsRequest) service.Result {
	old, res, ok := s.loadSetting()
	if !ok {
		return res
	}
	// 组端口经网络组接口维护；本接口的端口字段非空才覆盖（留空保持库内原值）
	tcpPorts, err := easytier.ParsePorts(firstNonEmpty(req.TCPPorts, old.TCPPorts))
	if err != nil {
		return service.FailF(constant.CodeEasytierBadRequest, err.Error())
	}
	udpPorts, err := easytier.ParsePorts(firstNonEmpty(req.UDPPorts, old.UDPPorts))
	if err != nil {
		return service.FailF(constant.CodeEasytierBadRequest, err.Error())
	}
	adminTCPPorts, err := easytier.ParsePorts(firstNonEmpty(req.AdminTCPPorts, old.AdminTCPPorts, old.TCPPorts))
	if err != nil {
		return service.FailF(constant.CodeEasytierBadRequest, err.Error())
	}
	adminUDPPorts, err := easytier.ParsePorts(firstNonEmpty(req.AdminUDPPorts, old.AdminUDPPorts, old.UDPPorts))
	if err != nil {
		return service.FailF(constant.CodeEasytierBadRequest, err.Error())
	}
	rpcPortal := strings.TrimSpace(req.RpcPortal)
	if rpcPortal == "" {
		rpcPortal = easytier.DefaultRPCPortal
	}
	newSetting := *old
	newSetting.Enabled = req.Enabled
	// 接入端口模式：空保持原模式（老库空值按 manual）；env 时生效值恒为环境变量 SERVER_PORT，
	// 保存进库的 listen_port 同步写生效值（环境缺变量时保留本次提交值作兜底）；manual 时以提交值为准
	listenPortMode := old.ListenPortMode
	if strings.TrimSpace(req.ListenPortMode) != "" {
		listenPortMode = strings.TrimSpace(req.ListenPortMode)
	}
	if listenPortMode != models.EasytierListenPortEnv && listenPortMode != models.EasytierListenPortManual {
		return service.FailF(constant.CodeEasytierBadRequest, "接入端口模式不合法（须为自动 env 或手动 manual）")
	}
	newSetting.ListenPortMode = listenPortMode
	if listenPortMode == models.EasytierListenPortEnv {
		if p := easytier.ListenPortFromEnv(); p > 0 {
			newSetting.ListenPort = p
		} else {
			newSetting.ListenPort = req.ListenPort
		}
	} else {
		newSetting.ListenPort = req.ListenPort
	}
	newSetting.VirtualIP = strings.TrimSpace(req.VirtualIP)
	if req.VirtualPrefixLen != 0 {
		newSetting.VirtualPrefixLen = req.VirtualPrefixLen
	}
	newSetting.NetworkName = strings.TrimSpace(req.NetworkName)
	newSetting.TCPPorts = easytier.PortsString(tcpPorts)
	newSetting.UDPPorts = easytier.PortsString(udpPorts)
	newSetting.AdminTCPPorts = easytier.PortsString(adminTCPPorts)
	newSetting.AdminUDPPorts = easytier.PortsString(adminUDPPorts)
	newSetting.CorePath = strings.TrimSpace(req.CorePath)
	newSetting.RpcPortal = rpcPortal
	publicHost := strings.TrimSpace(req.PublicHost)
	if strings.Contains(publicHost, "://") || strings.ContainsAny(publicHost, "/ \t\r\n") {
		return service.FailF(constant.CodeEasytierBadRequest, "公网地址不合法（只填 IP 或域名，不要带协议和端口）")
	}
	newSetting.PublicHost = publicHost
	newSetting.WgEnabled = req.WgEnabled
	newSetting.WgPort = req.WgPort

	etSettings := easytier.Settings{
		Enabled:          newSetting.Enabled,
		ListenPort:       newSetting.ListenPort,
		VirtualIP:        newSetting.VirtualIP,
		VirtualPrefixLen: newSetting.VirtualPrefixLen,
		NetworkName:      newSetting.NetworkName,
		TCPPorts:         tcpPorts,
		UDPPorts:         udpPorts,
		AdminTCPPorts:    adminTCPPorts,
		AdminUDPPorts:    adminUDPPorts,
		CorePath:         newSetting.CorePath,
		RpcPortal:        newSetting.RpcPortal,
		WgEnabled:        newSetting.WgEnabled,
		WgPort:           newSetting.WgPort,
	}
	if err := easytier.ValidateSettings(etSettings, s.mgmtPort); err != nil {
		logger.Logger.Infof("EasyTier 设置参数错误, api: %s, err: %v", actor.Path, err)
		return service.FailF(constant.CodeEasytierBadRequest, err.Error())
	}
	// 网段变更护栏：改前缀长度（或服务器虚拟 IP）后，已登记设备地址必须仍在新网段内，
	// 否则这些设备的隧道地址与 Hub 网段不一致会直接失效——先挡住并说明（放宽大网段恒安全）。
	if easytier.NormalizePrefixLen(newSetting.VirtualPrefixLen) != easytier.NormalizePrefixLen(old.VirtualPrefixLen) || newSetting.VirtualIP != old.VirtualIP {
		newSubnet, serr := subnetOfSetting(&newSetting)
		if serr != nil {
			return service.FailF(constant.CodeEasytierBadRequest, serr.Error())
		}
		devices, derr := s.deviceDao.List()
		if derr != nil {
			logger.Logger.Errorf("校验虚拟网段变更失败, err: %v", derr)
			return service.Fail(constant.CodeEasytierDBError)
		}
		outside := 0
		for _, d := range devices {
			if !easytier.ContainsIP(newSubnet, d.VirtualIP) {
				outside++
			}
		}
		if outside > 0 {
			return service.FailF(constant.CodeEasytierBadRequest, fmt.Sprintf("新虚拟网段 %s 不包含 %d 台已登记设备的地址：请先删除这些设备，或选择更大的网段（更小的前缀长度）", newSubnet, outside))
		}
	}
	// 先把新设置编译成渲染输入验证端口/密钥等渲染期约束，编译过了才落库
	cfg, err := s.buildConfig(&newSetting)
	if err != nil {
		return service.FailF(constant.CodeEasytierBadRequest, err.Error())
	}
	if _, err := easytier.RenderConfig(cfg); err != nil {
		return service.FailF(constant.CodeEasytierBadRequest, err.Error())
	}

	// 网络密码：非空且与当前不同才写入密钥文件，并计入“需要重启核心”的变更
	//（network_identity 只能随渲染生效；改完已接入的客户端须用新密码重连）。
	newSecret := strings.TrimSpace(req.NetworkSecret)
	secretChanged := false
	if newSecret != "" {
		if err := easytier.ValidateSecret(newSecret); err != nil {
			return service.FailF(constant.CodeEasytierBadRequest, err.Error())
		}
		current, err := s.mgr.EnsureSecret()
		if err != nil {
			return service.FailF(constant.CodeEasytierConfigInvalid, err.Error())
		}
		secretChanged = current != newSecret
	}

	if err := s.settingDao.Save(&newSetting); err != nil {
		logger.Logger.Errorf("保存 EasyTier 设置失败, err: %v", err)
		return service.Fail(constant.CodeEasytierDBError)
	}
	if secretChanged {
		if err := s.mgr.SetSecret(newSecret); err != nil {
			logger.Logger.Errorf("保存网络密钥失败, err: %v", err)
			return service.FailF(constant.CodeEasytierConfigInvalid, err.Error())
		}
		logger.Logger.Infof("EasyTier 网络密钥已更换, api: %s, username: %s（已接入客户端须更新密码）", actor.Path, actor.Username)
		// 用新密钥重新编译渲染输入，供下面的重启/热更新使用
		if rebuilt, err := s.buildConfig(&newSetting); err == nil {
			cfg = rebuilt
		}
	}

	// 内置组端口与设置历史列互为镜像：落库后把本次端口同步进组表，再按组表重建渲染输入
	if err := s.mirrorBuiltinGroups(&newSetting); err != nil {
		logger.Logger.Errorf("同步内置网络组端口失败, err: %v", err)
		return service.Fail(constant.CodeEasytierDBError)
	}
	if rebuilt, err := s.buildConfig(&newSetting); err != nil {
		return service.FailF(constant.CodeEasytierBadRequest, err.Error())
	} else {
		cfg = rebuilt
	}

	// 设置已落库：先刷新管理员接入信息文件（停机改设置时文件内容同样保持最新）
	s.writeAdminJoinFile()
	// 接入端口/启停变更时同步同端口订阅服务的 TCP 监听（与核心进程启停相互独立）
	s.syncSubscribeServer()
	if s.mgr.Running() {
		restart := secretChanged ||
			old.ListenPort != newSetting.ListenPort ||
			old.ListenPortMode != newSetting.ListenPortMode ||
			old.VirtualIP != newSetting.VirtualIP ||
			easytier.NormalizePrefixLen(old.VirtualPrefixLen) != easytier.NormalizePrefixLen(newSetting.VirtualPrefixLen) ||
			old.NetworkName != newSetting.NetworkName ||
			old.CorePath != newSetting.CorePath ||
			old.RpcPortal != newSetting.RpcPortal ||
			old.WgEnabled != newSetting.WgEnabled ||
			old.WgPort != newSetting.WgPort
		if restart {
			logger.Logger.Infof("EasyTier 核心设置变更，重启核心, api: %s", actor.Path)
			if err := s.mgr.Restart(cfg); err != nil {
				logger.Logger.Errorf("重启 easytier-core 失败, err: %v", err)
				return classifyStartErr(err)
			}
		} else if res := s.applyACL(); res.Code != 200 {
			return res
		}
	}
	return service.Msg("update success", s.toView(&newSetting))
}
