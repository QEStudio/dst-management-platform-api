// Package easytier 是 EasyTier 模块的业务层：设置、接入设备、进程控制与 ACL 热更新。
// 只依赖 service.Result / dao / easytier 核心包，不出现 gin；同端口订阅服务
// 例外地直接使用 net/http 标准库（见 subscribe_server.go），不引入框架细节。
package easytier

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"dst-management-platform-api/constant"
	"dst-management-platform-api/database/dao"
	"dst-management-platform-api/database/models"
	"dst-management-platform-api/easytier"
	"dst-management-platform-api/logger"
	"dst-management-platform-api/service"
)

// Service EasyTier 模块业务实现
type Service struct {
	settingDao *dao.EasytierSettingDAO
	deviceDao  *dao.EasytierDeviceDAO
	groupDao   *dao.EasytierGroupDAO
	roomDao    *dao.RoomDAO // 服务列表展示（房间游戏端口由服务端标记下发）
	worldDao   *dao.WorldDAO
	mgr        *easytier.Manager
	mgmtPort   int // DMP 自身监听端口（-bind），管理口内置防火墙的雕刻对象

	subMu   sync.Mutex // 同端口订阅服务状态锁
	subSrv  *http.Server
	subPort int // 同端口订阅服务当前 TCP 端口，0 表示未另起监听（走面板主端口）

	pubIPMu         sync.Mutex // 公网 IP 自动识别缓存锁
	pubIP           string     // 最近一次识别到的公网出口 IP（空=尚未识别到）
	pubIPUntil      time.Time  // pubIP 有效期（成功后 30 分钟）
	pubIPFailUntil  time.Time  // 识别失败后的冷却期（2 分钟内不再重复查外网）
	pubIPRefreshing bool       // 是否已有识别在进行中（防并发重复查外网）
}

// New 创建 Service（Manager 内部构造，运行时目录由 run.go 按 dbpath 传入）
func New(settingDao *dao.EasytierSettingDAO, deviceDao *dao.EasytierDeviceDAO, groupDao *dao.EasytierGroupDAO, roomDao *dao.RoomDAO, worldDao *dao.WorldDAO, runtimeDir, coreOverride, cliOverride string, mgmtPort int) *Service {
	return &Service{
		settingDao: settingDao,
		deviceDao:  deviceDao,
		groupDao:   groupDao,
		roomDao:    roomDao,
		worldDao:   worldDao,
		mgr:        easytier.NewManager(runtimeDir, coreOverride, cliOverride),
		mgmtPort:   mgmtPort,
	}
}

// Shutdown 面板退出时停掉 easytier-core（run.go 里 defer 调用，与 API 的 Stop 区分）
func (s *Service) Shutdown() {
	s.stopSubscribeServer()
	if err := s.mgr.Stop(); err != nil {
		logger.Logger.Errorf("面板退出时停止 easytier-core 失败, err: %v", err)
	}
}

// Autostart 面板启动时按设置拉起服务器。设置未启用直接返回 nil；
// 拉起失败由调用方记 Warn 后继续起面板（组网是附加能力，不拖垮管理面板）。
func (s *Service) Autostart() error {
	setting, err := s.settingDao.Get()
	if err != nil {
		return fmt.Errorf("读取 EasyTier 设置失败: %w", err)
	}
	if !setting.Enabled {
		return nil
	}
	// 默认管理员设备随启动自动创建（存量库已有管理员时不动），并在启动日志打印其订阅
	adminDevice, _, err := s.ensureDefaultAdminDevice(setting)
	if err != nil {
		return fmt.Errorf("确保默认管理员设备失败: %w", err)
	}
	cfg, err := s.buildConfig(setting)
	if err != nil {
		return err
	}
	if err := s.mgr.Start(cfg); err != nil {
		return err
	}
	s.syncExitProxyEnv(cfg)
	logger.Logger.Infof("EasyTier 服务器随面板启动: 虚拟IP=%s 接入 udp://0.0.0.0:%d 网络=%s", cfg.VirtualIP, cfg.ListenPort, cfg.NetworkName)
	s.logAdminSubscribeInfo(adminDevice)
	if cfg.WgEnabled {
		logger.Logger.Infof("EasyTier WireGuard 门户随面板启动: udp://0.0.0.0:%d（具名客户端入网，标准 WG 客户端导入每设备一份 .conf）", cfg.EffectiveWgPort())
	}
	s.syncSubscribeServer()
	return nil
}

// loadSetting 读单行设置，失败转 DB 错误结果
func (s *Service) loadSetting() (*models.EasytierSetting, service.Result, bool) {
	setting, err := s.settingDao.Get()
	if err != nil {
		logger.Logger.Errorf("读取 EasyTier 设置失败, err: %v", err)
		return nil, service.Fail(constant.CodeEasytierDBError), false
	}
	return applyListenPortMode(setting), service.Result{}, true
}

// resolveListenPort 解析接入端口的生效值：模式为 env（自动）且环境变量 SERVER_PORT 合法时
// 恒用环境变量（平台分配端口场景，面板里改了也会被拉回）；其余情况（manual 手动模式、
// 老库空模式、或 env 模式但环境无此变量）用库里保存的 listen_port。
func resolveListenPort(setting *models.EasytierSetting) int {
	if setting.ListenPortMode == models.EasytierListenPortEnv {
		if p := easytier.ListenPortFromEnv(); p > 0 {
			return p
		}
	}
	return setting.ListenPort
}

// applyListenPortMode 返回把 ListenPort 换成生效值的设置副本（不改库里的原始行视图，供各读路径统一使用）。
func applyListenPortMode(setting *models.EasytierSetting) *models.EasytierSetting {
	if setting.ListenPortMode != models.EasytierListenPortEnv {
		return setting
	}
	cp := *setting
	cp.ListenPort = resolveListenPort(setting)
	return &cp
}

// wgPortOf 返回设置对应的门户实际监听端口（未启用返回 0）。
func wgPortOf(setting *models.EasytierSetting) int {
	return easytier.Settings{ListenPort: setting.ListenPort, WgEnabled: setting.WgEnabled, WgPort: setting.WgPort}.EffectiveWgPort()
}

// subnetOfSetting 按设置的虚拟 IP + 前缀长度推导虚拟网段（老库前缀为 0 时按 /24）
func subnetOfSetting(setting *models.EasytierSetting) (string, error) {
	return easytier.SubnetOfPrefix(setting.VirtualIP, setting.VirtualPrefixLen)
}

// buildConfig 把库里的设置 + 密钥 + 设备登记拼成渲染输入
func (s *Service) buildConfig(setting *models.EasytierSetting) (easytier.Config, error) {
	setting = applyListenPortMode(setting)
	secret, err := s.mgr.EnsureSecret()
	if err != nil {
		return easytier.Config{}, err
	}
	wgKey := ""
	if setting.WgEnabled {
		wgKey, err = s.mgr.EnsureWgKey()
		if err != nil {
			return easytier.Config{}, err
		}
	}
	tcpPorts, err := easytier.ParsePorts(setting.TCPPorts)
	if err != nil {
		return easytier.Config{}, fmt.Errorf("TCP 放行端口不合法: %w", err)
	}
	udpPorts, err := easytier.ParsePorts(setting.UDPPorts)
	if err != nil {
		return easytier.Config{}, fmt.Errorf("UDP 放行端口不合法: %w", err)
	}
	// 管理员网络组端口：存量库新列为空时按默认网络组兜底（不做数据迁移）
	adminTCPPorts, err := easytier.ParsePorts(firstNonEmpty(setting.AdminTCPPorts, setting.TCPPorts))
	if err != nil {
		return easytier.Config{}, fmt.Errorf("管理员网络组 TCP 放行端口不合法: %w", err)
	}
	adminUDPPorts, err := easytier.ParsePorts(firstNonEmpty(setting.AdminUDPPorts, setting.UDPPorts))
	if err != nil {
		return easytier.Config{}, fmt.Errorf("管理员网络组 UDP 放行端口不合法: %w", err)
	}
	devices, err := s.deviceDao.List()
	if err != nil {
		return easytier.Config{}, fmt.Errorf("读取接入设备失败: %w", err)
	}
	groups, err := s.loadGroups(setting)
	if err != nil {
		return easytier.Config{}, fmt.Errorf("读取网络组失败: %w", err)
	}
	cfg := easytier.Config{
		Settings: easytier.Settings{
			Enabled:          setting.Enabled,
			ListenPort:       setting.ListenPort,
			VirtualIP:        setting.VirtualIP,
			VirtualPrefixLen: setting.VirtualPrefixLen,
			NetworkName:      setting.NetworkName,
			TCPPorts:         tcpPorts,
			UDPPorts:         udpPorts,
			AdminTCPPorts:    adminTCPPorts,
			AdminUDPPorts:    adminUDPPorts,
			CorePath:         setting.CorePath,
			RpcPortal:        setting.RpcPortal,
			WgEnabled:        setting.WgEnabled,
			WgPort:           setting.WgPort,
			WgPrivateKey:     wgKey,
		},
		NetworkSecret: secret,
		MgmtPort:      s.mgmtPort,
		Groups:        groups,
	}
	for i := range devices {
		d := &devices[i]
		secret, err := s.ensureDeviceSecret(d)
		if err != nil {
			return easytier.Config{}, fmt.Errorf("生成设备 %s 接入密钥失败: %w", d.VirtualIP, err)
		}
		view := easytier.Device{
			ID: d.ID, Name: d.Name, VirtualIP: d.VirtualIP, IsAdmin: d.IsAdmin,
			Group:   easytier.EffectiveGroupOf(easytier.Device{IsAdmin: d.IsAdmin, Group: d.Group}),
			Enabled: d.Enabled,
			Secret:  secret,
		}
		cfg.Devices = append(cfg.Devices, view)
		// 代理组启用设备进入 Hub 出口名单（虚拟 IP 排序保证渲染稳定）
		if view.Enabled && view.Group == easytier.GroupProxy {
			cfg.ExitNodes = append(cfg.ExitNodes, view.VirtualIP)
		}
	}
	sort.Strings(cfg.ExitNodes)
	if len(cfg.ExitNodes) > 0 {
		cfg.ExitSocks5Portal = easytier.ExitSocks5Portal
	}
	return cfg, nil
}

// syncExitProxyEnv 代理出口就绪后让面板进程自身的下载流量走 Hub 回环 SOCKS5
// （steamcmd 经 BashCMD 继承面板环境、Go http 默认客户端走 ProxyFromEnvironment，
// 两者都吃 ALL_PROXY）。用户已显式设置 ALL_PROXY 时不覆盖。
func (s *Service) syncExitProxyEnv(cfg easytier.Config) {
	if len(cfg.ExitNodes) == 0 {
		return
	}
	portal := cfg.ExitSocks5Portal
	if portal == "" {
		portal = easytier.ExitSocks5Portal
	}
	proxyURL := "socks5://" + portal
	if os.Getenv("ALL_PROXY") == "" {
		_ = os.Setenv("ALL_PROXY", proxyURL)
	}
	if os.Getenv("all_proxy") == "" {
		_ = os.Setenv("all_proxy", proxyURL)
	}
	logger.Logger.Infof("EasyTier 代理出口已就绪: 面板下载流量经 %s 出网（出口节点 %s）", proxyURL, strings.Join(cfg.ExitNodes, ","))
}

// newDeviceSecret 生成一台设备独有的接入密钥（48 位十六进制，满足密钥字符集校验）
func newDeviceSecret() (string, error) {
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// ensureDeviceSecret 返回设备已存的接入密钥，为空时生成并落库（存量设备惰性迁移：
// 老库设备升级后首次渲染/下发即补齐密钥，并随本次渲染进 Hub 名册）
func (s *Service) ensureDeviceSecret(device *models.EasytierDevice) (string, error) {
	if strings.TrimSpace(device.DeviceSecret) != "" {
		return device.DeviceSecret, nil
	}
	secret, err := newDeviceSecret()
	if err != nil {
		return "", err
	}
	if err := s.deviceDao.SetDeviceSecret(device.ID, secret); err != nil {
		return "", err
	}
	device.DeviceSecret = secret
	return secret, nil
}

// applyAfterDeviceChange 设备增删改后的统一收尾：名册（peer_secrets）是 Hub 启动期配置，
// 热更新 ACL 改不了它，必须重启核心让新名册生效（吊销/换密钥即时生效）；
// 核心未运行则等下次启动按新渲染生效。始终刷新管理员接入信息文件。
func (s *Service) applyAfterDeviceChange() service.Result {
	if !s.mgr.Running() {
		s.writeAdminJoinFile()
		return service.Success(nil)
	}
	setting, res, ok := s.loadSetting()
	if !ok {
		return res
	}
	cfg, err := s.buildConfig(setting)
	if err != nil {
		logger.Logger.Errorf("设备名册变更后渲染配置失败, err: %v", err)
		return service.FailF(constant.CodeEasytierApplyACLFail, err.Error())
	}
	logger.Logger.Infof("EasyTier 设备名册变更，重启核心同步每设备密钥与 ACL")
	if err := s.mgr.Restart(cfg); err != nil {
		logger.Logger.Errorf("重启 easytier-core 同步设备名册失败, err: %v", err)
		return classifyStartErr(err)
	}
	s.syncExitProxyEnv(cfg)
	return service.Success(nil)
}

// applyACL 把当前设置+设备渲染成 ACL 文件并热更新运行中的核心（端口/设备变更后调用）。
// 核心未运行返回 NotRunning 结果，由调用方决定是否把失败暴露给前端。
func (s *Service) applyACL() service.Result {
	if !s.mgr.Running() {
		return service.Fail(constant.CodeEasytierNotRunning)
	}
	setting, res, ok := s.loadSetting()
	if !ok {
		return res
	}
	cfg, err := s.buildConfig(setting)
	if err != nil {
		logger.Logger.Errorf("渲染 EasyTier ACL 前置数据失败, err: %v", err)
		return service.FailF(constant.CodeEasytierApplyACLFail, err.Error())
	}
	aclFile, err := s.mgr.WriteACLFile(cfg)
	if err != nil {
		logger.Logger.Errorf("写入 ACL 文件失败, err: %v", err)
		return service.FailF(constant.CodeEasytierApplyACLFail, err.Error())
	}
	effUDP := cfg.EffectiveUDPPorts()
	cli, err := s.mgr.Cli()
	if err != nil {
		logger.Logger.Errorf("定位 easytier-cli 失败, err: %v", err)
		return service.FailF(constant.CodeEasytierApplyACLFail, err.Error())
	}
	// cli 的 RPC 地址跟随启动时记录的地址；为与设置一致，显式对齐到设置里的回环口
	cli.Portal = cfg.RpcPortal
	if err := cli.ApplyACL(aclFile, effUDP); err != nil {
		logger.Logger.Errorf("热更新 ACL 失败, err: %v", err)
		return service.FailF(constant.CodeEasytierApplyACLFail, err.Error())
	}
	return service.Success(nil)
}

// applyACLIfRunning 设备变更后的统一收尾：运行中就热更新；未运行则等下次启动按新渲染生效。
// 不论核心是否在跑，都先刷新管理员接入信息文件（admin-join.txt）。
func (s *Service) applyACLIfRunning() service.Result {
	if !s.mgr.Running() {
		s.writeAdminJoinFile()
		return service.Success(nil)
	}
	// 启用 WG 门户时设备/组变更会改门户具名客户端名册（渲染期生成，ACL 热更新改不了它），
	// 统一走重启核心：新渲染的 server.toml 同时带上新 ACL 与新客户端名册。
	setting, res, ok := s.loadSetting()
	if !ok {
		return res
	}
	if setting.WgEnabled {
		cfg, err := s.buildConfig(setting)
		if err != nil {
			logger.Logger.Errorf("WG 门户变更后渲染配置失败, err: %v", err)
			return service.FailF(constant.CodeEasytierApplyACLFail, err.Error())
		}
		logger.Logger.Infof("EasyTier WG 门户名册变更，重启核心同步客户端名册与 ACL")
		if err := s.mgr.Restart(cfg); err != nil {
			logger.Logger.Errorf("重启 easytier-core 同步 WG 门户失败, err: %v", err)
			return classifyStartErr(err)
		}
		return service.Success(nil)
	}
	return s.applyACL()
}

// writeAdminJoinFile 按库内当前设置+设备刷新管理员接入信息文件（失败仅记日志，不阻业务流程）。
func (s *Service) writeAdminJoinFile() {
	setting, _, ok := s.loadSetting()
	if !ok {
		return
	}
	cfg, err := s.buildConfig(setting)
	if err != nil {
		logger.Logger.Warnf("刷新管理员接入信息文件前置数据失败, err: %v", err)
		return
	}
	if _, err := s.mgr.WriteAdminJoinInfo(cfg); err != nil {
		logger.Logger.Warnf("刷新管理员接入信息文件失败, err: %v", err)
	}
}

// firstNonEmpty 返回第一个非空（去空白后）字符串，全空返回空串。
func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// classifyStartErr 把 Manager.Start 的错误归类到错误码。
func classifyStartErr(err error) service.Result {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "找不到 easytier-core"), strings.Contains(msg, "路径不可执行"):
		return service.FailF(constant.CodeEasytierCoreNotFound, msg)
	case strings.Contains(msg, "--check-config"):
		return service.FailF(constant.CodeEasytierConfigInvalid, msg)
	default:
		return service.FailF(constant.CodeEasytierStartFail, msg)
	}
}
