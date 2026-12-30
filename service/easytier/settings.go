package easytier

import (
	"os"
	"strings"

	"dst-management-platform-api/constant"
	"dst-management-platform-api/database/models"
	"dst-management-platform-api/easytier"
	"dst-management-platform-api/logger"
	"dst-management-platform-api/service"
)

// SettingsRequest 设置更新入参（字符串端口列表，沿用 server/start.sh 的 ET_TCP_PORTS 形式）。
// NetworkSecret 非空才改（只写不回读）：改网络密码会让已接入客户端失效，须同步更新客户端。
type SettingsRequest struct {
	Enabled       bool   `json:"enabled"`
	ListenPort    int    `json:"listenPort"`
	VirtualIP     string `json:"virtualIP"`
	NetworkName   string `json:"networkName"`
	NetworkSecret string `json:"networkSecret"`
	TCPPorts      string `json:"tcpPorts"`
	UDPPorts      string `json:"udpPorts"`
	CorePath      string `json:"corePath"`
	RpcPortal     string `json:"rpcPortal"`
}

// SettingsView 设置展示模型：落库字段 + 渲染后的有效值（雕刻后端口、无 TUN 强制说明、二进制探测结果）
type SettingsView struct {
	models.EasytierSetting
	VirtualSubnet        string `json:"virtualSubnet"`
	NoTun                bool   `json:"noTun"` // 恒为 true，前端只能展示不能改
	MgmtPort             int    `json:"mgmtPort"`
	EffectiveTCPPorts    string `json:"effectiveTcpPorts"` // 管理口已从通用放行中雕刻后的列表
	EffectiveUDPPorts    string `json:"effectiveUdpPorts"`
	CorePathResolved     string `json:"corePathResolved"`
	CliPathResolved      string `json:"cliPathResolved"`
	CoreFound            bool   `json:"coreFound"`
	HasSecret            bool   `json:"hasSecret"`
	RuntimeDir           string `json:"runtimeDir"`
	ListenPortEnvDefault int    `json:"listenPortEnvDefault"` // 环境 SERVER_PORT 派生的初值（面板里存过的 listenPort 优先于它）
}

func (s *Service) toView(setting *models.EasytierSetting) SettingsView {
	view := SettingsView{EasytierSetting: *setting, NoTun: true, MgmtPort: s.mgmtPort, RuntimeDir: s.mgr.RuntimeDir(), ListenPortEnvDefault: easytier.DefaultListenPortFromEnv()}
	if subnet, err := easytier.SubnetOf(setting.VirtualIP); err == nil {
		view.VirtualSubnet = subnet
	}
	if tcpPorts, err := easytier.ParsePorts(setting.TCPPorts); err == nil {
		if udpPorts, err := easytier.ParsePorts(setting.UDPPorts); err == nil {
			cfg := easytier.Config{Settings: easytier.Settings{TCPPorts: tcpPorts, UDPPorts: udpPorts}, MgmtPort: s.mgmtPort}
			effTCP, effUDP := cfg.EffectivePorts()
			view.EffectiveTCPPorts = easytier.PortsString(effTCP)
			view.EffectiveUDPPorts = easytier.PortsString(effUDP)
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
	tcpPorts, err := easytier.ParsePorts(req.TCPPorts)
	if err != nil {
		return service.FailF(constant.CodeEasytierBadRequest, err.Error())
	}
	udpPorts, err := easytier.ParsePorts(req.UDPPorts)
	if err != nil {
		return service.FailF(constant.CodeEasytierBadRequest, err.Error())
	}
	rpcPortal := strings.TrimSpace(req.RpcPortal)
	if rpcPortal == "" {
		rpcPortal = easytier.DefaultRPCPortal
	}
	newSetting := *old
	newSetting.Enabled = req.Enabled
	newSetting.ListenPort = req.ListenPort
	newSetting.VirtualIP = strings.TrimSpace(req.VirtualIP)
	newSetting.NetworkName = strings.TrimSpace(req.NetworkName)
	newSetting.TCPPorts = easytier.PortsString(tcpPorts)
	newSetting.UDPPorts = easytier.PortsString(udpPorts)
	newSetting.CorePath = strings.TrimSpace(req.CorePath)
	newSetting.RpcPortal = rpcPortal

	etSettings := easytier.Settings{
		Enabled:     newSetting.Enabled,
		ListenPort:  newSetting.ListenPort,
		VirtualIP:   newSetting.VirtualIP,
		NetworkName: newSetting.NetworkName,
		TCPPorts:    tcpPorts,
		UDPPorts:    udpPorts,
		CorePath:    newSetting.CorePath,
		RpcPortal:   newSetting.RpcPortal,
	}
	if err := easytier.ValidateSettings(etSettings, s.mgmtPort); err != nil {
		logger.Logger.Infof("EasyTier 设置参数错误, api: %s, err: %v", actor.Path, err)
		return service.FailF(constant.CodeEasytierBadRequest, err.Error())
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

	if s.mgr.Running() {
		restart := secretChanged ||
			old.ListenPort != newSetting.ListenPort ||
			old.VirtualIP != newSetting.VirtualIP ||
			old.NetworkName != newSetting.NetworkName ||
			old.CorePath != newSetting.CorePath ||
			old.RpcPortal != newSetting.RpcPortal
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
