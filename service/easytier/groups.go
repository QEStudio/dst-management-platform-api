package easytier

import (
	"errors"
	"fmt"
	"sort"
	"strconv"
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
	Remark            string   `json:"remark"`
	RoomID            int      `json:"roomID"`  // >0 为房间托管组（随房间自动同步）
	RoomIDs           []int    `json:"roomIDs"` // 自定义组关联的房间（渲染时并入这些房间的端口）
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
	RoomIDs  []int  `json:"roomIDs"` // 关联房间：成员同时获得这些房间的世界端口
}

// GroupUpdateRequest 编辑网络组入参：Name 为目标组名（不可空），
// NewName 非空且与 Name 不同时执行改名（仅自定义组）；端口用指针区分
// "字段缺失=不改"与"空字符串=清空本组端口"（普通组出厂即为空）。
type GroupUpdateRequest struct {
	Name     string  `json:"name"`
	NewName  string  `json:"newName"`
	TCPPorts *string `json:"tcpPorts"`
	UDPPorts *string `json:"udpPorts"`
	RoomIDs  *[]int  `json:"roomIDs"` // nil=不改；非 nil=替换关联房间（空数组=清空）
}

// GroupByNameRequest 按组名删除入参
type GroupByNameRequest struct {
	Name string `json:"name"`
}

// ensureGroups 组表为空时按设置历史列种子化内置组（老库首启、无迁移脚本）；
// 存量库则补齐新内置组（proxy）并把管理员组仍等于旧默认（8080/53）的端口
// 升级为全端口（1-65535，保护端口渲染时雕刻）。幂等：每次调用都安全。
func (s *Service) ensureGroups(setting *models.EasytierSetting) error {
	count, err := s.groupDao.Count(nil)
	if err != nil {
		return err
	}
	if count == 0 {
		adminTCP := firstNonEmpty(setting.AdminTCPPorts, setting.TCPPorts)
		adminUDP := firstNonEmpty(setting.AdminUDPPorts, setting.UDPPorts)
		seed := []models.EasytierGroup{
			{Name: easytier.GroupDefault, TCPPorts: setting.TCPPorts, UDPPorts: setting.UDPPorts, Builtin: true, SortOrder: 1},
			{Name: easytier.GroupAdmin, TCPPorts: adminTCP, UDPPorts: adminUDP, Builtin: true, SortOrder: 2},
			{Name: easytier.GroupProxy, TCPPorts: "", UDPPorts: "", Builtin: true, SortOrder: 3},
		}
		for i := range seed {
			// 内置组同样先生成实令牌：内置组空串令牌会撞唯一约束，整表种子化失败
			token, err := s.newGroupSubscribeToken()
			if err != nil {
				return err
			}
			seed[i].SubscribeToken = token
			if err := s.groupDao.Create(&seed[i]); err != nil {
				return err
			}
		}
		logger.Logger.Infof("EasyTier 内置网络组已按历史设置种子化生成")
		return nil
	}
	// 存量库：代理组补齐
	if _, err := s.groupDao.GetByName(easytier.GroupProxy); errors.Is(err, gorm.ErrRecordNotFound) {
		token, terr := s.newGroupSubscribeToken()
		if terr != nil {
			return terr
		}
		proxy := models.EasytierGroup{Name: easytier.GroupProxy, Builtin: true, SortOrder: 3, SubscribeToken: token}
		if err := s.groupDao.Create(&proxy); err != nil {
			return err
		}
		logger.Logger.Infof("EasyTier 代理网络组已补齐生成")
	} else if err != nil {
		return err
	}
	// 存量库：管理员组端口仍是旧默认 8080/53 时升级为全端口（管理员手动改过的端口不覆盖）
	if row, err := s.groupDao.GetByName(easytier.GroupAdmin); err == nil {
		if row.TCPPorts == "8080" && row.UDPPorts == "53" {
			row.TCPPorts, row.UDPPorts = easytier.DefaultAdminTCPPorts, easytier.DefaultAdminUDPPorts
			if err := s.groupDao.Update(row); err != nil {
				return err
			}
			if setting.AdminTCPPorts == "8080" && setting.AdminUDPPorts == "53" {
				setting.AdminTCPPorts, setting.AdminUDPPorts = row.TCPPorts, row.UDPPorts
				_ = s.settingDao.Save(setting)
			}
			logger.Logger.Infof("EasyTier 管理员网络组端口已升级为全部非保护端口")
		}
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		return err
	}
	return nil
}

// roomIDsToString 房间 ID 列表去重排序后逗号拼接入库。
func roomIDsToString(ids []int) string {
	seen := map[int]bool{}
	out := []string{}
	for _, id := range ids {
		if id <= 0 || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, strconv.Itoa(id))
	}
	sort.Strings(out)
	return strings.Join(out, ",")
}

// stringToRoomIDs 解析入库的房间 ID 逗号串。
func stringToRoomIDs(s string) []int {
	out := []int{}
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if n, err := strconv.Atoi(part); err == nil && n > 0 {
			out = append(out, n)
		}
	}
	return out
}

// validateRoomIDs 校验关联房间都已有房间托管组（组存在才说明房间存在且同步过）。
func (s *Service) validateRoomIDs(ids []int) error {
	for _, id := range ids {
		if id <= 0 {
			continue
		}
		if _, err := s.groupDao.GetByRoomID(id); err != nil {
			return fmt.Errorf("关联的房间 %d 不存在或尚未同步网络组", id)
		}
	}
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
		groups = append(groups, easytier.Group{Name: row.Name, TCPPorts: tcpPorts, UDPPorts: udpPorts, RoomID: row.RoomID, RoomIDs: stringToRoomIDs(row.RoomIDs)})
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

func (s *Service) toGroupView(setting *models.EasytierSetting, row *models.EasytierGroup) GroupView {
	// 生效端口须用全组列表求值：通用组并入全部房间、自定义组并入关联房间都在渲染层发生
	allGroups, _ := s.loadGroups(setting)
	cfg := easytier.Config{
		Settings: easytier.Settings{
			ListenPort: setting.ListenPort, RpcPortal: setting.RpcPortal,
			WgEnabled: setting.WgEnabled, WgPort: setting.WgPort,
		},
		MgmtPort: s.mgmtPort,
		Groups:   allGroups,
	}
	effTCP, effUDP := cfg.EffectiveGroupPorts(row.Name)
	count, _ := s.groupDao.CountMembers(row.Name)
	members, _ := s.groupDao.MemberNames(row.Name)
	if members == nil {
		members = []string{}
	}
	return GroupView{
		ID: row.ID, Name: row.Name, Remark: row.Remark, RoomID: row.RoomID, RoomIDs: stringToRoomIDs(row.RoomIDs),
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
		views = append(views, s.toGroupView(setting, &rows[i]))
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
	if err := easytier.ValidateGroupPortsEx("网络组 "+name, tcpPorts, udpPorts, setting.ListenPort, easytier.RPCPort(setting.RpcPortal), wgPortOf(setting), name == easytier.GroupAdmin); err != nil {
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
	if name == easytier.GroupDefault || name == easytier.GroupAdmin || name == easytier.GroupProxy {
		return service.Fail(constant.CodeEasytierGroupExists)
	}
	if s.groupExists(name) {
		return service.Fail(constant.CodeEasytierGroupExists)
	}
	tcpPorts, udpPorts, err := s.parseGroupPorts(setting, name, req.TCPPorts, req.UDPPorts)
	if err != nil {
		return service.FailF(constant.CodeEasytierBadRequest, err.Error())
	}
	if err := s.validateRoomIDs(req.RoomIDs); err != nil {
		return service.FailF(constant.CodeEasytierBadRequest, err.Error())
	}
	// 同设备：组订阅令牌唯一列，建组时就生成实令牌，避免空串撞唯一约束
	groupToken, err := s.newGroupSubscribeToken()
	if err != nil {
		logger.Logger.Errorf("生成网络组订阅令牌失败, err: %v", err)
		return service.Fail(constant.CodeEasytierDBError)
	}
	group := models.EasytierGroup{
		Name: name, TCPPorts: easytier.PortsString(tcpPorts), UDPPorts: easytier.PortsString(udpPorts), RoomIDs: roomIDsToString(req.RoomIDs),
		SortOrder: 100, SubscribeToken: groupToken,
	}
	if err := s.groupDao.Create(&group); err != nil {
		logger.Logger.Errorf("新建 EasyTier 网络组失败, err: %v", err)
		return service.Fail(constant.CodeEasytierDBError)
	}
	logger.Logger.Infof("EasyTier 网络组已新建, api: %s, username: %s, group: %s", actor.Path, actor.Username, name)
	if res := s.applyACLIfRunning(); res.Code != 200 {
		return res
	}
	return service.Msg("easytier group created", s.toGroupView(setting, &group))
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
	if renaming && group.RoomID > 0 {
		return service.FailF(constant.CodeEasytierGroupRoomManaged, name)
	}
	if renaming {
		if group.Builtin {
			return service.Fail(constant.CodeEasytierGroupBuiltin)
		}
		if err := easytier.ValidateGroupName(newName); err != nil {
			return service.FailF(constant.CodeEasytierBadRequest, err.Error())
		}
		if newName == easytier.GroupDefault || newName == easytier.GroupAdmin || newName == easytier.GroupProxy || s.groupExists(newName) {
			return service.Fail(constant.CodeEasytierGroupExists)
		}
	}
	tcpStr, udpStr := group.TCPPorts, group.UDPPorts
	if req.TCPPorts != nil {
		tcpStr = *req.TCPPorts
	}
	if req.UDPPorts != nil {
		udpStr = *req.UDPPorts
	}
	tcpPorts, udpPorts, err := s.parseGroupPorts(setting, name, tcpStr, udpStr)
	if err != nil {
		return service.FailF(constant.CodeEasytierBadRequest, err.Error())
	}
	group.TCPPorts = easytier.PortsString(tcpPorts)
	group.UDPPorts = easytier.PortsString(udpPorts)
	// 自定义组可关联房间（成员并入房间端口）；内置/房间托管组不适用，忽略该字段
	if !group.Builtin && group.RoomID == 0 && req.RoomIDs != nil {
		if err := s.validateRoomIDs(*req.RoomIDs); err != nil {
			return service.FailF(constant.CodeEasytierBadRequest, err.Error())
		}
		group.RoomIDs = roomIDsToString(*req.RoomIDs)
	}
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
	return service.Msg("easytier group updated", s.toGroupView(setting, group))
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
	if group.RoomID > 0 {
		return service.FailF(constant.CodeEasytierGroupRoomManaged, name)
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

// RoomGroupName 房间托管网络组的组名（与房间一一对应，rooms.id 不变则组不变）。
func RoomGroupName(roomID int) string {
	return "room-" + strconv.Itoa(roomID)
}

// ValidateRoomPorts 房间建/改前的 EasyTier 侧端口预警：检查世界端口是否撞保留端口
// （接入/RPC/WG/管理口）、其它房间组或组内非饥荒服务端口，冲突则拒绝并说明原因。
// EasyTier 未启用时直接放行（无组网占用）；房间层 checkGamePort 仍是跨房间唯一的第一道关。
func (s *Service) ValidateRoomPorts(roomID int, ports []int) error {
	setting, _, ok := s.loadSetting()
	if !ok {
		return fmt.Errorf("读取 EasyTier 设置失败，无法校验房间端口冲突")
	}
	if !setting.Enabled {
		return nil
	}
	if err := s.ensureGroups(setting); err != nil {
		return err
	}
	groups, err := s.loadGroups(setting)
	if err != nil {
		return err
	}
	wgPort := 0
	if setting.WgEnabled {
		wgPort = wgPortOf(setting)
	}
	if p, why := easytier.RoomPortConflict(ports, setting.ListenPort, easytier.RPCPort(setting.RpcPortal), wgPort, s.mgmtPort, groups, roomID); p != 0 {
		return fmt.Errorf("端口 %d 冲突：%s，请更换房间端口", p, why)
	}
	return nil
}

// SyncRoomGroup 把一个 DMP 房间同步为 EasyTier 网络组：组名 room-<id>，
// TCP 不放行（DST 世界流量全走 UDP），UDP 放行该房间各世界的 server_port +
// authentication_port。房间创建时端口冲突已在房间层 checkGamePort 保证
// （跨房间不重复），这里再过一遍 EasyTier 端口禁令（接入/RPC 端口）：
// 命中禁令只回报错误，房间本身不受影响（调用方记 Warn 即可）。
// 房间更名/改端口后重复调用即完成同步（upsert）；组内设备归属不变。
func (s *Service) SyncRoomGroup(roomID int, roomName string, udpPorts []int) error {
	setting, res, ok := s.loadSetting()
	if !ok {
		return fmt.Errorf("%s", res.Msg)
	}
	if err := s.ensureGroups(setting); err != nil {
		return fmt.Errorf("初始化网络组失败: %w", err)
	}
	name := RoomGroupName(roomID)
	seen := map[int]bool{}
	udpStrs := []string{}
	for _, p := range udpPorts {
		if p <= 0 || seen[p] {
			continue
		}
		seen[p] = true
		udpStrs = append(udpStrs, strconv.Itoa(p))
	}
	sort.Strings(udpStrs)
	if err := easytier.ValidateGroupPorts("网络组 "+name, []string{}, udpStrs, setting.ListenPort, easytier.RPCPort(setting.RpcPortal), wgPortOf(setting)); err != nil {
		return err
	}
	udpStr := easytier.PortsString(udpStrs)
	row, err := s.groupDao.GetByRoomID(roomID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		// 按组名再查一次，兼容历史上手工建过的同名组
		row, err = s.groupDao.GetByName(name)
	}
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return fmt.Errorf("读取房间网络组失败: %w", err)
	}
	if errors.Is(err, gorm.ErrRecordNotFound) || row == nil {
		token, terr := s.newGroupSubscribeToken()
		if terr != nil {
			return fmt.Errorf("生成房间网络组订阅令牌失败: %w", terr)
		}
		row = &models.EasytierGroup{
			Name: name, Remark: roomName, RoomID: roomID,
			TCPPorts: "", UDPPorts: udpStr, SortOrder: 200, SubscribeToken: token,
		}
		if err := s.groupDao.Create(row); err != nil {
			return fmt.Errorf("新建房间网络组失败: %w", err)
		}
	} else {
		row.Remark, row.RoomID = roomName, roomID
		row.TCPPorts, row.UDPPorts = "", udpStr
		if err := s.groupDao.Update(row); err != nil {
			return fmt.Errorf("更新房间网络组失败: %w", err)
		}
	}
	logger.Logger.Infof("EasyTier 房间网络组已同步, group: %s, udp: %s", name, udpStr)
	if res := s.applyACLIfRunning(); res.Code != 200 {
		return fmt.Errorf("%s", res.Msg)
	}
	return nil
}

// RemoveRoomGroup 房间删除时移除其托管网络组：组内设备先迁回默认网络组
// （默认组出厂不放行任何端口，等于即时收回该房间的访问面）。
func (s *Service) RemoveRoomGroup(roomID int) error {
	row, err := s.groupDao.GetByRoomID(roomID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("读取房间网络组失败: %w", err)
	}
	if err := s.groupDao.RenameMembers(row.Name, easytier.GroupDefault); err != nil {
		return fmt.Errorf("迁移房间网络组成员失败: %w", err)
	}
	if err := s.groupDao.Delete(row); err != nil {
		return fmt.Errorf("删除房间网络组失败: %w", err)
	}
	logger.Logger.Infof("EasyTier 房间网络组已移除, group: %s", row.Name)
	if res := s.applyACLIfRunning(); res.Code != 200 {
		return fmt.Errorf("%s", res.Msg)
	}
	return nil
}
