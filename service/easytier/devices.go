package easytier

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"dst-management-platform-api/constant"
	"dst-management-platform-api/database/models"
	"dst-management-platform-api/easytier"
	"dst-management-platform-api/logger"
	"dst-management-platform-api/service"

	"gorm.io/gorm"
)

// DeviceView 设备展示模型：登记信息 + 实时对等状态
// RxBytes/TxBytes/LatMs 为 easytier-cli peer list 的原文计数（人类可读串），
// 按单台设备粒度；组粒度的端口命中数看 /acl/stats。
type DeviceView struct {
	models.EasytierDevice
	Online      bool   `json:"online"`
	Hostname    string `json:"hostname,omitempty"`
	TunnelProto string `json:"tunnelProto,omitempty"`
	RxBytes     string `json:"rxBytes,omitempty"`
	TxBytes     string `json:"txBytes,omitempty"`
	LatMs       string `json:"latMs,omitempty"`
}

// DeviceListData 设备列表响应：登记设备 + 已连上但未登记的对等节点（便于识别陌生接入）
type DeviceListData struct {
	Devices           []DeviceView    `json:"devices"`
	UnregisteredPeers []easytier.Peer `json:"unregisteredPeers"`
	Running           bool            `json:"running"`
}

// DeviceCreateRequest 登记设备入参；VirtualIP 留空自动分配网段内下一个空闲地址；
// Group 留空按默认网络组（登记设备永不自动成为管理员；管理员设备由面板启动时默认创建）
type DeviceCreateRequest struct {
	Name      string `json:"name"`
	Remark    string `json:"remark"`
	VirtualIP string `json:"virtualIP"`
	Group     string `json:"group"`
}

// DeviceUpdateRequest 编辑设备入参（指针字段表示不改该项）
type DeviceUpdateRequest struct {
	ID           int     `json:"id"`
	Name         *string `json:"name"`
	Remark       *string `json:"remark"`
	Enabled      *bool   `json:"enabled"`
	Group        *string `json:"group"`        // 网络组 default/admin（管理员设备锁定管理员组）
	RotateSecret *bool   `json:"rotateSecret"` // true 时轮换本设备接入密钥（旧客户端配置立即失效，其余设备不受影响）
}

// DeviceIDRequest 只带设备 ID 的入参（删除 / 转移管理员 / 连接参数）
type DeviceIDRequest struct {
	ID int `json:"id"`
}

func validDeviceName(name string) error {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > 32 {
		return fmt.Errorf("设备名长度须为 1-32 个字符")
	}
	for _, r := range name {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' || r == '_' || r == '.' {
			continue
		}
		return fmt.Errorf("设备名只允许字母、数字、中文与 -_. 字符")
	}
	return nil
}

// DevicesList 列出设备并与实时 peer 列表合并；顺带节流更新 LastSeenAt。
func (s *Service) DevicesList() service.Result {
	devices, err := s.deviceDao.List()
	if err != nil {
		logger.Logger.Errorf("读取接入设备失败, err: %v", err)
		return service.Fail(constant.CodeEasytierDBError)
	}
	setting, _, _ := s.loadSetting()

	peersByIP := map[string]easytier.Peer{}
	running := s.mgr.Running()
	if running {
		if cli, err := s.mgr.Cli(); err == nil {
			if peers, err := cli.Peers(); err == nil {
				for _, p := range peers {
					peersByIP[p.IPv4] = p
				}
			} else {
				logger.Logger.Warnf("读取 easytier peer 列表失败, err: %v", err)
			}
		}
	}

	views := make([]DeviceView, 0, len(devices))
	now := time.Now()
	for _, d := range devices {
		view := DeviceView{EasytierDevice: d}
		if p, ok := peersByIP[d.VirtualIP]; ok {
			view.Online = true
			view.Hostname = p.Hostname
			view.TunnelProto = p.TunnelProto
			view.RxBytes = p.RxBytes
			view.TxBytes = p.TxBytes
			view.LatMs = p.LatMs
			// GET 顺带记最近在线时间，60 秒内不重复写库
			if d.LastSeenAt == nil || now.Sub(*d.LastSeenAt) > time.Minute {
				seen := now
				d.LastSeenAt = &seen
				if err := s.deviceDao.Update(&d); err != nil {
					logger.Logger.Warnf("更新设备最近在线时间失败, err: %v", err)
				} else {
					view.LastSeenAt = &seen
				}
			}
		}
		views = append(views, view)
	}

	// 已连上但没登记的对等节点单独列出（排查陌生接入 / 先看到设备再补登记）
	unregistered := []easytier.Peer{}
	registered := map[string]bool{}
	for _, d := range devices {
		registered[d.VirtualIP] = true
	}
	for ip, p := range peersByIP {
		if setting != nil && ip == setting.VirtualIP {
			continue // 服务器自身
		}
		if !registered[ip] {
			unregistered = append(unregistered, p)
		}
	}

	return service.Success(DeviceListData{Devices: views, UnregisteredPeers: unregistered, Running: running})
}

// DeviceCreate 登记一台接入设备并自动分配虚拟 IP；管理员设备不由登记产生（见 ensureDefaultAdminDevice）。
func (s *Service) DeviceCreate(actor service.Actor, req DeviceCreateRequest) service.Result {
	return s.createDeviceInternal(actor, req, true)
}

// createDeviceInternal 登记单台设备；apply=true 时登记后立即重启核心同步名册（单发路径），
// 批量创建传 false 由调用方统一 apply 一次，避免逐台重启（几百台规模的操作问题）。
func (s *Service) createDeviceInternal(actor service.Actor, req DeviceCreateRequest, apply bool) service.Result {
	if err := validDeviceName(req.Name); err != nil {
		return service.FailF(constant.CodeEasytierBadRequest, err.Error())
	}
	remark := strings.TrimSpace(req.Remark)
	if utf8.RuneCountInString(remark) > 200 {
		return service.FailF(constant.CodeEasytierBadRequest, "备注不超过 200 个字符")
	}
	setting, res, ok := s.loadSetting()
	if !ok {
		return res
	}
	subnet, err := subnetOfSetting(setting)
	if err != nil {
		return service.FailF(constant.CodeEasytierBadRequest, err.Error())
	}
	used, err := s.deviceDao.UsedIPs()
	if err != nil {
		logger.Logger.Errorf("读取已占用虚拟 IP 失败, err: %v", err)
		return service.Fail(constant.CodeEasytierDBError)
	}
	used[setting.VirtualIP] = true
	// 已删除（吊销）设备的 IP 进墓碑后永不复用：被吊销客户端仍持有旧 IP 配置,
	// IP 若被分配给其他组的新设备, 旧配置即获得新组放行端口
	revokedIPs, err := s.deviceDao.RevokedIPs()
	if err != nil {
		logger.Logger.Errorf("读取吊销 IP 墓碑失败, err: %v", err)
		return service.Fail(constant.CodeEasytierDBError)
	}
	for ip := range revokedIPs {
		used[ip] = true
	}

	virtualIP := strings.TrimSpace(req.VirtualIP)
	if virtualIP != "" {
		ip := net.ParseIP(virtualIP)
		if ip == nil || ip.To4() == nil {
			return service.FailF(constant.CodeEasytierBadRequest, "指定的虚拟 IP 不合法")
		}
		virtualIP = ip.To4().String()
		// 必须在虚拟网段内、不是网络/广播地址、未被占用
		ip4 := ip.To4()
		_, ipnet, _ := net.ParseCIDR(subnet)
		broadcast := make(net.IP, 4)
		for i := 0; i < 4; i++ {
			broadcast[i] = ipnet.IP.To4()[i] | ^ipnet.Mask[i]
		}
		if !ipnet.Contains(ip4) || ip4.Equal(ipnet.IP.To4()) || ip4.Equal(broadcast) {
			return service.FailF(constant.CodeEasytierBadRequest, "指定的虚拟 IP 不在服务器虚拟网段内")
		}
		if revokedIPs[virtualIP] {
			return service.FailF(constant.CodeEasytierBadRequest, "指定的虚拟 IP 已随吊销设备作废，不可复用")
		}
		if used[virtualIP] {
			return service.FailF(constant.CodeEasytierBadRequest, "指定的虚拟 IP 已被占用")
		}
	} else {
		virtualIP, err = easytier.NextFreeIPPrefix(setting.VirtualIP, setting.VirtualPrefixLen, used)
		if err != nil {
			return service.FailF(constant.CodeEasytierBadRequest, err.Error())
		}
	}

	group := strings.TrimSpace(req.Group)
	if group == "" {
		group = easytier.GroupDefault
	}
	if err := s.ensureGroups(setting); err != nil {
		logger.Logger.Errorf("初始化 EasyTier 网络组失败, err: %v", err)
		return service.Fail(constant.CodeEasytierDBError)
	}
	if !s.groupExists(group) {
		return service.FailF(constant.CodeEasytierBadRequest, "网络组不存在，请先在网络组卡片里新建该组")
	}
	deviceSecret, err := newDeviceSecret()
	if err != nil {
		logger.Logger.Errorf("生成设备接入密钥失败, err: %v", err)
		return service.Fail(constant.CodeEasytierDBError)
	}
	// 订阅令牌唯一列不允许空串占位（第二行必撞唯一约束），登记时就生成实令牌
	subToken, err := s.newSubscribeToken()
	if err != nil {
		logger.Logger.Errorf("生成设备订阅令牌失败, err: %v", err)
		return service.Fail(constant.CodeEasytierDBError)
	}
	device := models.EasytierDevice{
		Name: strings.TrimSpace(req.Name), VirtualIP: virtualIP,
		IsAdmin: false, Group: group, Enabled: true, Remark: remark,
		DeviceSecret: deviceSecret, SubscribeToken: subToken,
	}
	if err := s.deviceDao.Create(&device); err != nil {
		logger.Logger.Errorf("登记接入设备失败, err: %v", err)
		return service.Fail(constant.CodeEasytierDBError)
	}
	if apply {
		if res := s.applyAfterDeviceChange(); res.Code != 200 {
			logger.Logger.Errorf("登记设备后同步设备名册失败（设备已落库，下次启动生效）, api: %s", actor.Path)
			return res
		}
	}
	return service.Msg("easytier device created", DeviceView{EasytierDevice: device})
}

// ensureDefaultAdminDevice 确保存在管理员设备（面板启动/手动启动 Hub 时调用）：
// 库中已有管理员设备（存量首设备管理员或转移后的管理员）时原样返回，
// 没有时创建默认管理员设备 admin（管理员组、独立密钥、自动分配 IP）。
// 登记设备不再自动成为管理员——管理员恒为这台默认设备，转移只能通过显式操作。
func (s *Service) ensureDefaultAdminDevice(setting *models.EasytierSetting) (*models.EasytierDevice, bool, error) {
	devices, err := s.deviceDao.List()
	if err != nil {
		return nil, false, err
	}
	used := map[string]bool{setting.VirtualIP: true}
	usedNames := map[string]bool{}
	for i := range devices {
		if devices[i].IsAdmin {
			return &devices[i], false, nil
		}
		used[devices[i].VirtualIP] = true
		usedNames[devices[i].Name] = true
	}
	revoked, err := s.deviceDao.RevokedIPs()
	if err != nil {
		return nil, false, err
	}
	for ip := range revoked {
		used[ip] = true
	}
	ip, err := easytier.NextFreeIPPrefix(setting.VirtualIP, setting.VirtualPrefixLen, used)
	if err != nil {
		return nil, false, err
	}
	name := "admin"
	for seq := 2; usedNames[name]; seq++ {
		name = fmt.Sprintf("admin-%d", seq)
	}
	secret, err := newDeviceSecret()
	if err != nil {
		return nil, false, err
	}
	token, err := s.newSubscribeToken()
	if err != nil {
		return nil, false, err
	}
	device := models.EasytierDevice{
		Name: name, VirtualIP: ip, IsAdmin: true, Group: easytier.GroupAdmin,
		Enabled: true, Remark: "面板默认管理员设备（随面板启动自动创建，管理组订阅对应设备）",
		DeviceSecret: secret, SubscribeToken: token,
	}
	if err := s.deviceDao.Create(&device); err != nil {
		return nil, false, err
	}
	logger.Logger.Infof("EasyTier 默认管理员设备已创建: name=%s 虚拟IP=%s（管理员组）", device.Name, device.VirtualIP)
	return &device, true, nil
}

// logAdminSubscribeInfo 在 Hub 启动后把管理员组订阅与管理员设备订阅打到启动日志，
// 供机主在没有面板时也能取到管理接入方式（完整链接：把 <服务器IP>:<接入端口> 拼在路径前）。
func (s *Service) logAdminSubscribeInfo(admin *models.EasytierDevice) {
	if admin != nil && admin.SubscribeToken != "" {
		logger.Logger.Infof("EasyTier 管理员设备订阅: /v3/easytier/subscribe/%s （完整链接: http://<服务器IP>:<接入端口>/v3/easytier/subscribe/%s）", admin.SubscribeToken, admin.SubscribeToken)
	}
	if group, err := s.groupDao.GetByName(easytier.GroupAdmin); err == nil && group.SubscribeToken != "" {
		logger.Logger.Infof("EasyTier 管理员组订阅: /v3/easytier/subscribe-group/%s （完整链接: http://<服务器IP>:<接入端口>/v3/easytier/subscribe-group/%s）", group.SubscribeToken, group.SubscribeToken)
	}
	logger.Logger.Infof("EasyTier 管理员接入信息文件: 数据目录 easytier/admin-join.txt")
}

// DeviceBatchCreateRequest 批量创建设备入参：按前缀自动编号命名（prefix-001…）
type DeviceBatchCreateRequest struct {
	NamePrefix string `json:"namePrefix"`
	Count      int    `json:"count"`
	Group      string `json:"group"`
	Remark     string `json:"remark"`
	// StartIP 可选：强制指定首台虚拟 IP，其后依次递增（每台仍逐个校验网段/占用/墓碑）；
	// 留空则按网段空闲地址自动分配。单台登记的 DeviceCreateRequest.VirtualIP 同样是强制指定。
	StartIP string `json:"startIP"`
}

// DeviceBatchCreateData 批量创建结果
type DeviceBatchCreateData struct {
	Created int          `json:"created"`
	Devices []DeviceView `json:"devices"`
}

// DeviceBatchCreate 一次创建多台设备（各自独立密钥/IP），名册只同步一次重启。
// 上限受虚拟网段容量约束（设置的前缀长度决定，/24 时约 253 台、/16 时约 6.5 万台），地址耗尽时在已创建数处停止并报错。
func (s *Service) DeviceBatchCreate(actor service.Actor, req DeviceBatchCreateRequest) service.Result {
	if req.Count < 1 || req.Count > 500 {
		return service.FailF(constant.CodeEasytierBadRequest, "批量创建数量须在 1-500 之间")
	}
	prefix := strings.TrimSpace(req.NamePrefix)
	if prefix == "" {
		prefix = "device"
	}
	if err := validDeviceName(prefix + "-001"); err != nil {
		return service.FailF(constant.CodeEasytierBadRequest, err.Error())
	}
	existing, err := s.deviceDao.List()
	if err != nil {
		logger.Logger.Errorf("批量创建读取已有设备失败, err: %v", err)
		return service.Fail(constant.CodeEasytierDBError)
	}
	usedNames := map[string]bool{}
	seq := 1
	for _, d := range existing {
		usedNames[d.Name] = true
		if strings.HasPrefix(d.Name, prefix+"-") {
			seq++
		}
	}
	// 强制起始 IP：解析一次，后续每台在上次地址上递增并逐个走单台登记的完整校验
	var cursor uint32
	forcedIP := strings.TrimSpace(req.StartIP) != ""
	if forcedIP {
		ip := net.ParseIP(strings.TrimSpace(req.StartIP))
		if ip == nil || ip.To4() == nil {
			return service.FailF(constant.CodeEasytierBadRequest, "指定的起始虚拟 IP 不合法")
		}
		cursor = binary.BigEndian.Uint32([]byte(ip.To4()))
	}
	created := make([]DeviceView, 0, req.Count)
	for len(created) < req.Count {
		name := fmt.Sprintf("%s-%03d", prefix, seq)
		seq++
		if usedNames[name] {
			continue
		}
		devReq := DeviceCreateRequest{Name: name, Group: req.Group, Remark: req.Remark}
		if forcedIP {
			devReq.VirtualIP = net.IP([]byte{byte(cursor >> 24), byte(cursor >> 16), byte(cursor >> 8), byte(cursor)}).String()
		}
		res := s.createDeviceInternal(actor, devReq, false)
		if res.Code != 200 {
			if len(created) > 0 {
				_ = s.applyAfterDeviceChange()
				return service.FailF(constant.CodeEasytierBadRequest, fmt.Sprintf("已创建 %d 台后停止：%v", len(created), res.MsgArgs))
			}
			return res
		}
		created = append(created, res.Data.(DeviceView))
		usedNames[name] = true
		if forcedIP {
			cursor++
		}
	}
	if res := s.applyAfterDeviceChange(); res.Code != 200 {
		logger.Logger.Errorf("批量登记设备后同步设备名册失败（已落库 %d 台，下次启动生效）, api: %s", len(created), actor.Path)
		return res
	}
	logger.Logger.Infof("EasyTier 批量创建设备完成, api: %s, username: %s, count: %d, prefix: %s", actor.Path, actor.Username, len(created), prefix)
	return service.Msg("easytier devices batch created", DeviceBatchCreateData{Created: len(created), Devices: created})
}

// DeviceUpdate 改名 / 备注 / 启停。管理员设备不能禁用：先转移管理员再禁用。
func (s *Service) DeviceUpdate(actor service.Actor, req DeviceUpdateRequest) service.Result {
	device, err := s.deviceDao.GetByID(req.ID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return service.Fail(constant.CodeEasytierDeviceNotFound)
		}
		logger.Logger.Errorf("读取接入设备失败, err: %v", err)
		return service.Fail(constant.CodeEasytierDBError)
	}
	if req.Name != nil {
		if err := validDeviceName(*req.Name); err != nil {
			return service.FailF(constant.CodeEasytierBadRequest, err.Error())
		}
		device.Name = strings.TrimSpace(*req.Name)
	}
	if req.Remark != nil {
		if utf8.RuneCountInString(*req.Remark) > 200 {
			return service.FailF(constant.CodeEasytierBadRequest, "备注不超过 200 个字符")
		}
		device.Remark = strings.TrimSpace(*req.Remark)
	}
	if req.Group != nil {
		g := strings.TrimSpace(*req.Group)
		setting, res, ok := s.loadSetting()
		if !ok {
			return res
		}
		if err := s.ensureGroups(setting); err != nil {
			logger.Logger.Errorf("初始化 EasyTier 网络组失败, err: %v", err)
			return service.Fail(constant.CodeEasytierDBError)
		}
		if !s.groupExists(g) {
			return service.FailF(constant.CodeEasytierBadRequest, "网络组不存在，请先在网络组卡片里新建该组")
		}
		if device.IsAdmin && g != easytier.GroupAdmin {
			return service.FailF(constant.CodeEasytierBadRequest, "管理员设备必须属于管理员网络组，请先把管理员设备转移到其他设备")
		}
		device.Group = g
	}
	if req.Enabled != nil {
		if !*req.Enabled && device.IsAdmin {
			return service.FailF(constant.CodeEasytierBadRequest, "管理员设备不能禁用，请先把管理员设备转移到其他设备")
		}
		device.Enabled = *req.Enabled
	}
	if req.RotateSecret != nil && *req.RotateSecret {
		secret, err := newDeviceSecret()
		if err != nil {
			logger.Logger.Errorf("轮换设备接入密钥失败, err: %v", err)
			return service.Fail(constant.CodeEasytierDBError)
		}
		device.DeviceSecret = secret // 随 Update 落库；重启后旧配置握手即被拒
		logger.Logger.Infof("EasyTier 设备接入密钥已轮换, api: %s, device: %d(%s)", actor.Path, device.ID, device.VirtualIP)
	}
	if err := s.deviceDao.Update(device); err != nil {
		logger.Logger.Errorf("更新接入设备失败, err: %v", err)
		return service.Fail(constant.CodeEasytierDBError)
	}
	if res := s.applyAfterDeviceChange(); res.Code != 200 {
		return res
	}
	return service.Msg("easytier device updated", DeviceView{EasytierDevice: *device})
}

// DeviceDelete 删除登记。管理员设备不能直接删：先转移管理员。
func (s *Service) DeviceDelete(actor service.Actor, req DeviceIDRequest) service.Result {
	device, err := s.deviceDao.GetByID(req.ID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return service.Fail(constant.CodeEasytierDeviceNotFound)
		}
		logger.Logger.Errorf("读取接入设备失败, err: %v", err)
		return service.Fail(constant.CodeEasytierDBError)
	}
	if device.IsAdmin {
		return service.FailF(constant.CodeEasytierBadRequest, "管理员设备不能删除，请先把管理员设备转移到其他设备")
	}
	// 先写吊销墓碑再删登记：删后该 IP 不进任何放行规则、且永不复用,
	// 旧客户端配置重连只命中全量 DROP（墓碑先行保证删失败时也不会出现 IP 被复用的窗口）
	if err := s.deviceDao.RevokeIP(device.VirtualIP); err != nil {
		logger.Logger.Errorf("吊销设备 IP 失败, err: %v", err)
		return service.Fail(constant.CodeEasytierDBError)
	}
	if err := s.deviceDao.Delete(device); err != nil {
		logger.Logger.Errorf("删除接入设备失败, err: %v", err)
		return service.Fail(constant.CodeEasytierDBError)
	}
	if res := s.applyAfterDeviceChange(); res.Code != 200 {
		return res
	}
	return service.Msg("easytier device deleted", nil)
}

// DeviceTransferAdmin 把唯一的管理口访问资格转移到目标设备（目标同时被启用）。
func (s *Service) DeviceTransferAdmin(actor service.Actor, req DeviceIDRequest) service.Result {
	device, err := s.deviceDao.GetByID(req.ID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return service.Fail(constant.CodeEasytierDeviceNotFound)
		}
		logger.Logger.Errorf("读取接入设备失败, err: %v", err)
		return service.Fail(constant.CodeEasytierDBError)
	}
	if err := s.deviceDao.ClearAdmin(); err != nil {
		logger.Logger.Errorf("清理管理员设备标记失败, err: %v", err)
		return service.Fail(constant.CodeEasytierDBError)
	}
	device.IsAdmin = true
	device.Group = easytier.GroupAdmin // 管理员设备恒属管理员网络组（原管理员已在 ClearAdmin 里降回默认组）
	device.Enabled = true
	if err := s.deviceDao.Update(device); err != nil {
		logger.Logger.Errorf("转移管理员设备失败, err: %v", err)
		return service.Fail(constant.CodeEasytierDBError)
	}
	logger.Logger.Infof("EasyTier 管理员设备已转移, api: %s, username: %s, device: %d(%s)", actor.Path, actor.Username, device.ID, device.VirtualIP)
	if res := s.applyAfterDeviceChange(); res.Code != 200 {
		return res
	}
	return service.Msg("easytier admin transferred", DeviceView{EasytierDevice: *device})
}

// ClientConfig 返回某台设备的连接参数卡片（仅管理员可看，含网络密钥）。
// 服务端侧的 IP/端口/网络名/密钥与客户端配置一一对应；公网地址面板无法得知，
// 给出占位形式由管理员填服务器公网 IP 或域名。
type ClientConfigData struct {
	NetworkName       string `json:"networkName"`
	NetworkSecret     string `json:"networkSecret"`
	ListenPort        int    `json:"listenPort"`
	PeerAddress       string `json:"peerAddress"`
	ServerVirtualIP   string `json:"serverVirtualIP"`
	VirtualSubnet     string `json:"virtualSubnet"`
	DeviceVirtualIP   string `json:"deviceVirtualIP,omitempty"`
	DeviceName        string `json:"deviceName,omitempty"`
	Group             string `json:"group,omitempty"` // 设备所属网络组 default/admin
	IsAdminDevice     bool   `json:"isAdminDevice"`
	MgmtPort          int    `json:"mgmtPort"`
	MgmtAccessible    bool   `json:"mgmtAccessible"` // 该设备能否经隧道访问管理面板
	EffectiveTCPPorts string `json:"effectiveTcpPorts"`
	EffectiveUDPPorts string `json:"effectiveUdpPorts"`
	ServerNoTun       bool   `json:"serverNoTun"` // 恒 true：服务器无 TUN（客户端不受此项约束）
}

func (s *Service) ClientConfig(deviceID int) service.Result {
	setting, res, ok := s.loadSetting()
	if !ok {
		return res
	}
	secret, err := s.mgr.EnsureSecret()
	if err != nil {
		return service.FailF(constant.CodeEasytierConfigInvalid, err.Error())
	}
	cfg, err := s.buildConfig(setting)
	if err != nil {
		return service.FailF(constant.CodeEasytierConfigInvalid, err.Error())
	}
	effTCP, effUDP := cfg.EffectivePorts()
	subnet, _ := subnetOfSetting(setting)

	data := ClientConfigData{
		NetworkName: setting.NetworkName, NetworkSecret: secret,
		ListenPort:      setting.ListenPort,
		PeerAddress:     fmt.Sprintf("udp://<服务器公网IP或域名>:%d", setting.ListenPort),
		ServerVirtualIP: setting.VirtualIP, VirtualSubnet: subnet,
		MgmtPort: s.mgmtPort, ServerNoTun: true,
		EffectiveTCPPorts: easytier.PortsString(effTCP),
		EffectiveUDPPorts: easytier.PortsString(effUDP),
	}
	data.Group = easytier.GroupDefault
	if deviceID > 0 {
		device, err := s.deviceDao.GetByID(deviceID)
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return service.Fail(constant.CodeEasytierDeviceNotFound)
			}
			logger.Logger.Errorf("读取接入设备失败, err: %v", err)
			return service.Fail(constant.CodeEasytierDBError)
		}
		data.DeviceVirtualIP = device.VirtualIP
		data.DeviceName = device.Name
		// 客户端实际用的密钥是本设备独有密钥（buildConfig 已惰性补齐存量设备）；
		// 卡片里展示它而不是全网共享密钥，照抄即可连上（管理员设备看自己的那把）
		if device.DeviceSecret != "" {
			data.NetworkSecret = device.DeviceSecret
		}
		data.Group = easytier.EffectiveGroupOf(easytier.Device{IsAdmin: device.IsAdmin, Group: device.Group})
		data.IsAdminDevice = device.IsAdmin
		// 有效端口按该设备所属网络组（管理口始终雕刻；管理员设备另行靠管理口专属规则访问管理口）
		gTCP, gUDP := cfg.EffectiveGroupPorts(data.Group)
		data.EffectiveTCPPorts = easytier.PortsString(gTCP)
		data.EffectiveUDPPorts = easytier.PortsString(gUDP)
		admin := cfg.AdminDevice()
		data.MgmtAccessible = admin != nil && admin.VirtualIP == device.VirtualIP
	}
	return service.Success(data)
}
