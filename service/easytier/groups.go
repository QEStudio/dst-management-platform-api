package easytier

import (
	"errors"
	"strings"

	"dst-management-platform-api/constant"
	"dst-management-platform-api/database/models"
	"dst-management-platform-api/easytier"
	"dst-management-platform-api/logger"
	"dst-management-platform-api/service"

	"gorm.io/gorm"
)

// 网络组管理业务：组 = 名字 + 本组 TCP/UDP 放行端口，设备按组名归组，
// 组端口只对本组成员生效（ACL 按成员 /32 渲染）。内置组 default/admin 不可删、
// 不可改名（管理员组还决定管理口规则的归属语义），可改端口；自定义组可增删改名
// （改名时成员设备同步迁移，组内有设备时禁止删除）。
// 内置组的端口与 easytier_settings 的历史列互为镜像（双向同步），保证旧客户端/接口不翻车。

// GroupView 网络组展示模型：原始端口 + 管理口雕刻后生效端口 + 成员
type GroupView struct {
	ID                int      `json:"id"`
	Name              string   `json:"name"`
	TCPPorts          string   `json:"tcpPorts"`
	UDPPorts          string   `json:"udpPorts"`
	EffectiveTCPPorts string   `json:"effectiveTcpPorts"` // 管理口已雕刻
	EffectiveUDPPorts string   `json:"effectiveUdpPorts"`
	Builtin           bool     `json:"builtin"`
	MemberCount       int64    `json:"memberCount"`
	Members           []string `json:"members"`
}

// GroupCreateRequest 新建自定义网络组入参
type GroupCreateRequest struct {
	Name     string `json:"name"`
	TCPPorts string `json:"tcpPorts"`
	UDPPorts string `json:"udpPorts"`
}

// GroupUpdateRequest 编辑网络组入参：Name 为目标组名（不可空），
// NewName 非空且与 Name 不同时执行改名（仅自定义组）；端口空字符串表示不改。
type GroupUpdateRequest struct {
	Name     string `json:"name"`
	NewName  string `json:"newName"`
	TCPPorts string `json:"tcpPorts"`
	UDPPorts string `json:"udpPorts"`
}

// GroupByNameRequest 按组名删除入参
type GroupByNameRequest struct {
	Name string `json:"name"`
}

// ensureGroups 组表为空时按设置历史列种子化内置组（老库首启、无迁移脚本）。
// 幂等：已有任意行就不动。
func (s *Service) ensureGroups(setting *models.EasytierSetting) error {
	count, err := s.groupDao.Count(nil)
	if err != nil {
		return err
	}
	if count > 0 {
		return nil
	}
	adminTCP := firstNonEmpty(setting.AdminTCPPorts, setting.TCPPorts)
	adminUDP := firstNonEmpty(setting.AdminUDPPorts, setting.UDPPorts)
	seed := []models.EasytierGroup{
		{Name: easytier.GroupDefault, TCPPorts: setting.TCPPorts, UDPPorts: setting.UDPPorts, Builtin: true, SortOrder: 1},
		{Name: easytier.GroupAdmin, TCPPorts: adminTCP, UDPPorts: adminUDP, Builtin: true, SortOrder: 2},
	}
	for i := range seed {
		if err := s.groupDao.Create(&seed[i]); err != nil {
			return err
		}
	}
	logger.Logger.Infof("EasyTier 内置网络组已按历史设置种子化生成")
	return nil
}

// loadGroups 保证组表有内置组后读出全部组并解析为渲染视图
func (s *Service) loadGroups(setting *models.EasytierSetting) ([]easytier.Group, error) {
	if err := s.ensureGroups(setting); err != nil {
		return nil, err
	}
	rows, err := s.groupDao.List()
	if err != nil {
		return nil, err
	}
	groups := make([]easytier.Group, 0, len(rows))
	for _, row := range rows {
		tcpPorts, err := easytier.ParsePorts(row.TCPPorts)
		if err != nil {
			return nil, err
		}
		udpPorts, err := easytier.ParsePorts(row.UDPPorts)
		if err != nil {
			return nil, err
		}
		groups = append(groups, easytier.Group{Name: row.Name, TCPPorts: tcpPorts, UDPPorts: udpPorts})
	}
	return groups, nil
}

// groupExists 校验组名在组表中存在（设备归组用）
func (s *Service) groupExists(name string) bool {
	_, err := s.groupDao.GetByName(name)
	return err == nil
}

// mirrorBuiltinGroups 把设置里的历史端口列同步到内置组行（设置保存路径调用）。
func (s *Service) mirrorBuiltinGroups(setting *models.EasytierSetting) error {
	pairs := []struct {
		name string
		tcp  string
		udp  string
	}{
		{easytier.GroupDefault, setting.TCPPorts, setting.UDPPorts},
		{easytier.GroupAdmin, firstNonEmpty(setting.AdminTCPPorts, setting.TCPPorts), firstNonEmpty(setting.AdminUDPPorts, setting.UDPPorts)},
	}
	for _, p := range pairs {
		row, err := s.groupDao.GetByName(p.name)
		if err != nil {
			continue // 内置组行缺失时由 ensureGroups 在下次 buildConfig 时补齐
		}
		row.TCPPorts, row.UDPPorts = p.tcp, p.udp
		if err := s.groupDao.Update(row); err != nil {
			return err
		}
	}
	return nil
}

// syncSettingMirror 把内置组行的端口回写到设置历史列（组编辑路径调用），保证两处一致。
func (s *Service) syncSettingMirror(setting *models.EasytierSetting, group *models.EasytierGroup) error {
	switch group.Name {
	case easytier.GroupDefault:
		setting.TCPPorts, setting.UDPPorts = group.TCPPorts, group.UDPPorts
	case easytier.GroupAdmin:
		setting.AdminTCPPorts, setting.AdminUDPPorts = group.TCPPorts, group.UDPPorts
	default:
		return nil
	}
	return s.settingDao.Save(setting)
}

func (s *Service) toGroupView(row *models.EasytierGroup) GroupView {
	tcpPorts, _ := easytier.ParsePorts(row.TCPPorts)
	udpPorts, _ := easytier.ParsePorts(row.UDPPorts)
	cfg := easytier.Config{
		MgmtPort: s.mgmtPort,
		Groups:   []easytier.Group{{Name: row.Name, TCPPorts: tcpPorts, UDPPorts: udpPorts}},
	}
	effTCP, effUDP := cfg.EffectiveGroupPorts(row.Name)
	count, _ := s.groupDao.CountMembers(row.Name)
	members, _ := s.groupDao.MemberNames(row.Name)
	if members == nil {
		members = []string{}
	}
	return GroupView{
		ID: row.ID, Name: row.Name,
		TCPPorts: row.TCPPorts, UDPPorts: row.UDPPorts,
		EffectiveTCPPorts: easytier.PortsString(effTCP),
		EffectiveUDPPorts: easytier.PortsString(effUDP),
		Builtin:           row.Builtin,
		MemberCount:       count,
		Members:           members,
	}
}

// GroupsList 列出全部网络组（内置组在前、自定义组在后由 SortOrder 保证）
func (s *Service) GroupsList() service.Result {
	setting, res, ok := s.loadSetting()
	if !ok {
		return res
	}
	if err := s.ensureGroups(setting); err != nil {
		logger.Logger.Errorf("初始化 EasyTier 网络组失败, err: %v", err)
		return service.Fail(constant.CodeEasytierDBError)
	}
	rows, err := s.groupDao.List()
	if err != nil {
		logger.Logger.Errorf("读取 EasyTier 网络组失败, err: %v", err)
		return service.Fail(constant.CodeEasytierDBError)
	}
	views := make([]GroupView, 0, len(rows))
	for i := range rows {
		views = append(views, s.toGroupView(&rows[i]))
	}
	return service.Success(views)
}

// parseGroupPorts 解析并校验一组端口（RPC/接入端口禁令），错误信息直供前端。
func (s *Service) parseGroupPorts(setting *models.EasytierSetting, name, tcpStr, udpStr string) ([]string, []string, error) {
	tcpPorts, err := easytier.ParsePorts(tcpStr)
	if err != nil {
		return nil, nil, err
	}
	udpPorts, err := easytier.ParsePorts(udpStr)
	if err != nil {
		return nil, nil, err
	}
	if err := easytier.ValidateGroupPorts("网络组 "+name, tcpPorts, udpPorts, setting.ListenPort, easytier.RPCPort(setting.RpcPortal)); err != nil {
		return nil, nil, err
	}
	return tcpPorts, udpPorts, nil
}

// GroupCreate 新建自定义网络组（default/admin 为保留名）。
func (s *Service) GroupCreate(actor service.Actor, req GroupCreateRequest) service.Result {
	setting, res, ok := s.loadSetting()
	if !ok {
		return res
	}
	if err := s.ensureGroups(setting); err != nil {
		logger.Logger.Errorf("初始化 EasyTier 网络组失败, err: %v", err)
		return service.Fail(constant.CodeEasytierDBError)
	}
	name := strings.TrimSpace(req.Name)
	if err := easytier.ValidateGroupName(name); err != nil {
		return service.FailF(constant.CodeEasytierBadRequest, err.Error())
	}
	if name == easytier.GroupDefault || name == easytier.GroupAdmin {
		return service.Fail(constant.CodeEasytierGroupExists)
	}
	if s.groupExists(name) {
		return service.Fail(constant.CodeEasytierGroupExists)
	}
	tcpPorts, udpPorts, err := s.parseGroupPorts(setting, name, req.TCPPorts, req.UDPPorts)
	if err != nil {
		return service.FailF(constant.CodeEasytierBadRequest, err.Error())
	}
	group := models.EasytierGroup{
		Name: name, TCPPorts: easytier.PortsString(tcpPorts), UDPPorts: easytier.PortsString(udpPorts),
		SortOrder: 100,
	}
	if err := s.groupDao.Create(&group); err != nil {
		logger.Logger.Errorf("新建 EasyTier 网络组失败, err: %v", err)
		return service.Fail(constant.CodeEasytierDBError)
	}
	logger.Logger.Infof("EasyTier 网络组已新建, api: %s, username: %s, group: %s", actor.Path, actor.Username, name)
	if res := s.applyACLIfRunning(); res.Code != 200 {
		return res
	}
	return service.Msg("easytier group created", s.toGroupView(&group))
}

// GroupUpdate 编辑网络组端口（空字符串=不改）；自定义组可改名（成员设备同步迁移），
// 内置组不可改名（改名走此接口时回报受保护）。
func (s *Service) GroupUpdate(actor service.Actor, req GroupUpdateRequest) service.Result {
	setting, res, ok := s.loadSetting()
	if !ok {
		return res
	}
	if err := s.ensureGroups(setting); err != nil {
		logger.Logger.Errorf("初始化 EasyTier 网络组失败, err: %v", err)
		return service.Fail(constant.CodeEasytierDBError)
	}
	name := strings.TrimSpace(req.Name)
	group, err := s.groupDao.GetByName(name)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return service.Fail(constant.CodeEasytierGroupNotFound)
		}
		logger.Logger.Errorf("读取 EasyTier 网络组失败, err: %v", err)
		return service.Fail(constant.CodeEasytierDBError)
	}
	newName := strings.TrimSpace(req.NewName)
	renaming := newName != "" && newName != name
	if renaming {
		if group.Builtin {
			return service.Fail(constant.CodeEasytierGroupBuiltin)
		}
		if err := easytier.ValidateGroupName(newName); err != nil {
			return service.FailF(constant.CodeEasytierBadRequest, err.Error())
		}
		if newName == easytier.GroupDefault || newName == easytier.GroupAdmin || s.groupExists(newName) {
			return service.Fail(constant.CodeEasytierGroupExists)
		}
	}
	tcpStr, udpStr := group.TCPPorts, group.UDPPorts
	if strings.TrimSpace(req.TCPPorts) != "" {
		tcpStr = req.TCPPorts
	}
	if strings.TrimSpace(req.UDPPorts) != "" {
		udpStr = req.UDPPorts
	}
	tcpPorts, udpPorts, err := s.parseGroupPorts(setting, name, tcpStr, udpStr)
	if err != nil {
		return service.FailF(constant.CodeEasytierBadRequest, err.Error())
	}
	group.TCPPorts = easytier.PortsString(tcpPorts)
	group.UDPPorts = easytier.PortsString(udpPorts)
	if renaming {
		if err := s.groupDao.RenameMembers(name, newName); err != nil {
			logger.Logger.Errorf("迁移网络组成员失败, err: %v", err)
			return service.Fail(constant.CodeEasytierDBError)
		}
		group.Name = newName
	}
	if err := s.groupDao.Update(group); err != nil {
		logger.Logger.Errorf("更新 EasyTier 网络组失败, err: %v", err)
		return service.Fail(constant.CodeEasytierDBError)
	}
	// 内置组端口变更同步回设置历史列（镜像只保一处真相的另一半）
	if group.Builtin {
		if err := s.syncSettingMirror(setting, group); err != nil {
			logger.Logger.Errorf("同步内置网络组端口到设置失败, err: %v", err)
			return service.Fail(constant.CodeEasytierDBError)
		}
	}
	logger.Logger.Infof("EasyTier 网络组已更新, api: %s, username: %s, group: %s", actor.Path, actor.Username, group.Name)
	if res := s.applyACLIfRunning(); res.Code != 200 {
		return res
	}
	return service.Msg("easytier group updated", s.toGroupView(group))
}

// GroupDelete 删除自定义网络组：内置组受保护、组内有设备时拒绝（先把设备挪走）。
func (s *Service) GroupDelete(actor service.Actor, req GroupByNameRequest) service.Result {
	setting, res, ok := s.loadSetting()
	if !ok {
		return res
	}
	if err := s.ensureGroups(setting); err != nil {
		logger.Logger.Errorf("初始化 EasyTier 网络组失败, err: %v", err)
		return service.Fail(constant.CodeEasytierDBError)
	}
	name := strings.TrimSpace(req.Name)
	group, err := s.groupDao.GetByName(name)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return service.Fail(constant.CodeEasytierGroupNotFound)
		}
		logger.Logger.Errorf("读取 EasyTier 网络组失败, err: %v", err)
		return service.Fail(constant.CodeEasytierDBError)
	}
	if group.Builtin {
		return service.Fail(constant.CodeEasytierGroupBuiltin)
	}
	count, err := s.groupDao.CountMembers(name)
	if err != nil {
		logger.Logger.Errorf("统计网络组成员失败, err: %v", err)
		return service.Fail(constant.CodeEasytierDBError)
	}
	if count > 0 {
		return service.FailF(constant.CodeEasytierGroupHasDevices, name)
	}
	if err := s.groupDao.Delete(group); err != nil {
		logger.Logger.Errorf("删除 EasyTier 网络组失败, err: %v", err)
		return service.Fail(constant.CodeEasytierDBError)
	}
	logger.Logger.Infof("EasyTier 网络组已删除, api: %s, username: %s, group: %s", actor.Path, actor.Username, name)
	if res := s.applyACLIfRunning(); res.Code != 200 {
		return res
	}
	return service.Msg("easytier group deleted", nil)
}
