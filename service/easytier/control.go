package easytier

import (
	"dst-management-platform-api/constant"
	"dst-management-platform-api/easytier"
	"dst-management-platform-api/logger"
	"dst-management-platform-api/service"
)

// StatusView 面板启动页的状态总览
type StatusView struct {
	easytier.Status
	Enabled    bool   `json:"enabled"` // 库里的随面板自启开关（与当前进程是否在跑是两回事）
	VirtualIP  string `json:"virtualIP"`
	ListenPort int    `json:"listenPort"`
	PeerCount  int    `json:"peerCount"` // 含服务器自身的节点数；未运行或读取失败为 0
	MgmtPort   int    `json:"mgmtPort"`
}

func (s *Service) Status() service.Result {
	setting, res, ok := s.loadSetting()
	if !ok {
		return res
	}
	view := StatusView{
		Status: s.mgr.Status(), Enabled: setting.Enabled,
		VirtualIP: setting.VirtualIP, ListenPort: setting.ListenPort, MgmtPort: s.mgmtPort,
	}
	if view.Running {
		if cli, err := s.mgr.Cli(); err == nil {
			if peers, err := cli.Peers(); err == nil {
				view.PeerCount = len(peers)
			}
		}
	}
	return service.Success(view)
}

func (s *Service) Start(actor service.Actor) service.Result {
	setting, res, ok := s.loadSetting()
	if !ok {
		return res
	}
	cfg, err := s.buildConfig(setting)
	if err != nil {
		return service.FailF(constant.CodeEasytierStartFail, err.Error())
	}
	if err := s.mgr.Start(cfg); err != nil {
		logger.Logger.Errorf("启动 easytier-core 失败, api: %s, username: %s, err: %v", actor.Path, actor.Username, err)
		return classifyStartErr(err)
	}
	return service.Msg("easytier started", s.mgr.Status())
}

func (s *Service) Stop(actor service.Actor) service.Result {
	if err := s.mgr.Stop(); err != nil {
		logger.Logger.Errorf("停止 easytier-core 失败, api: %s, err: %v", actor.Path, err)
		return service.FailF(constant.CodeEasytierStopFail, err.Error())
	}
	return service.Msg("easytier stopped", s.mgr.Status())
}

func (s *Service) Restart(actor service.Actor) service.Result {
	setting, res, ok := s.loadSetting()
	if !ok {
		return res
	}
	cfg, err := s.buildConfig(setting)
	if err != nil {
		return service.FailF(constant.CodeEasytierStartFail, err.Error())
	}
	if err := s.mgr.Restart(cfg); err != nil {
		logger.Logger.Errorf("重启 easytier-core 失败, api: %s, err: %v", actor.Path, err)
		return classifyStartErr(err)
	}
	return service.Msg("easytier restarted", s.mgr.Status())
}

// Peers 透传 easytier-cli peer list（需核心在运行）
func (s *Service) Peers(actor service.Actor) service.Result {
	if !s.mgr.Running() {
		return service.Fail(constant.CodeEasytierNotRunning)
	}
	cli, err := s.mgr.Cli()
	if err != nil {
		return service.FailF(constant.CodeEasytierCliFail, err.Error())
	}
	peers, err := cli.Peers()
	if err != nil {
		logger.Logger.Errorf("读取 peer 列表失败, api: %s, err: %v", actor.Path, err)
		return service.FailF(constant.CodeEasytierCliFail, err.Error())
	}
	return service.Success(peers)
}

// ACLStats 透传 acl stats 原始 JSON（含每条规则命中统计；DROP 计数增长即拦截生效）
func (s *Service) ACLStats(actor service.Actor) service.Result {
	if !s.mgr.Running() {
		return service.Fail(constant.CodeEasytierNotRunning)
	}
	cli, err := s.mgr.Cli()
	if err != nil {
		return service.FailF(constant.CodeEasytierCliFail, err.Error())
	}
	stats, err := cli.ACLStats()
	if err != nil {
		logger.Logger.Errorf("读取 acl stats 失败, api: %s, err: %v", actor.Path, err)
		return service.FailF(constant.CodeEasytierCliFail, err.Error())
	}
	return service.Success(stats)
}

// ApplyACL 手动把当前设置+设备重新渲染并热更新（不重启、不掉隧道）
func (s *Service) ApplyACL(actor service.Actor) service.Result {
	res := s.applyACL()
	if res.Code != 200 {
		return res
	}
	return service.Msg("easytier acl applied", nil)
}
