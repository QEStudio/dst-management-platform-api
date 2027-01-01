package dao

import (
	"dst-management-platform-api/database/models"
	"dst-management-platform-api/easytier"

	"gorm.io/gorm"
)

// EasytierSettingDAO 管理 easytier_settings 单行设置，构造时补默认行（与 GlobalSettingDAO 同模式）。
type EasytierSettingDAO struct {
	BaseDAO[models.EasytierSetting]
}

func NewEasytierSettingDAO(db *gorm.DB) *EasytierSettingDAO {
	d := &EasytierSettingDAO{BaseDAO: *NewBaseDAO[models.EasytierSetting](db)}
	d.initDefault()
	return d
}

// listenPortSeedMode 新装时决定接入端口模式：启动环境带 SERVER_PORT → 自动（env），否则手动（manual）。
func listenPortSeedMode() string {
	if easytier.ListenPortFromEnv() > 0 {
		return models.EasytierListenPortEnv
	}
	return models.EasytierListenPortManual
}

func (d *EasytierSettingDAO) initDefault() {
	count, err := d.Count(nil)
	if err != nil {
		panic("数据库初始化失败: " + err.Error())
	}
	if count == 0 {
		setting := models.EasytierSetting{
			Enabled: true,
			// 接入端口初值取启动时环境 SERVER_PORT；环境里有该变量时默认走自动模式（跟随环境变量），
			// 否则手动模式用默认 11010（手动模式下保存后以库里的为准）
			ListenPort:       easytier.DefaultListenPortFromEnv(),
			ListenPortMode:   listenPortSeedMode(),
			VirtualIP:        easytier.DefaultVirtualIP,
			VirtualPrefixLen: easytier.DefaultPrefixLen,
			NetworkName:      easytier.DefaultNetworkName,
			TCPPorts:         easytier.DefaultTCPPorts,
			UDPPorts:         easytier.DefaultUDPPorts,
			AdminTCPPorts:    easytier.DefaultAdminTCPPorts,
			AdminUDPPorts:    easytier.DefaultAdminUDPPorts,
			RpcPortal:        easytier.DefaultRPCPortal,
		}
		if err := d.db.Create(&setting).Error; err != nil {
			panic("数据库初始化失败: " + err.Error())
		}
	}
}

// Get 取单行设置
func (d *EasytierSettingDAO) Get() (*models.EasytierSetting, error) {
	var setting models.EasytierSetting
	err := d.db.First(&setting).Error
	return &setting, err
}

// Save 保存单行设置
func (d *EasytierSettingDAO) Save(setting *models.EasytierSetting) error {
	return d.db.Save(setting).Error
}

// EasytierDeviceDAO 管理接入设备登记表
type EasytierDeviceDAO struct {
	BaseDAO[models.EasytierDevice]
}

func NewEasytierDeviceDAO(db *gorm.DB) *EasytierDeviceDAO {
	d := &EasytierDeviceDAO{BaseDAO: *NewBaseDAO[models.EasytierDevice](db)}
	// 构造时顺手对齐管理员设备的组别（单行更新，失败不阻启动：渲染层另有归一化兜底）
	_ = d.NormalizeAdminGroup()
	return d
}

// List 按虚拟 IP 顺序列出全部设备
func (d *EasytierDeviceDAO) List() ([]models.EasytierDevice, error) {
	devices := []models.EasytierDevice{}
	err := d.db.Order("virtual_ip asc").Find(&devices).Error
	return devices, err
}

// GetByID 按 ID 取设备，不存在返回 gorm.ErrRecordNotFound
func (d *EasytierDeviceDAO) GetByID(id int) (*models.EasytierDevice, error) {
	var device models.EasytierDevice
	err := d.db.First(&device, id).Error
	return &device, err
}

// GetBySubscribeToken 按订阅令牌查设备（订阅链接免登录拉取配置用，token 为空不命中）
func (d *EasytierDeviceDAO) GetBySubscribeToken(token string) (*models.EasytierDevice, error) {
	var device models.EasytierDevice
	err := d.db.Where("subscribe_token = ?", token).First(&device).Error
	return &device, err
}

// SetSubscribeToken 写入/轮换设备订阅令牌
func (d *EasytierDeviceDAO) SetSubscribeToken(id int, token string) error {
	return d.db.Model(&models.EasytierDevice{}).Where("id = ?", id).Update("subscribe_token", token).Error
}

// SetDeviceSecret 写入/轮换设备接入密钥（Hub 名册渲染唯一来源）
func (d *EasytierDeviceDAO) SetDeviceSecret(id int, secret string) error {
	return d.db.Model(&models.EasytierDevice{}).Where("id = ?", id).Update("device_secret", secret).Error
}

// UsedIPs 返回已占用的虚拟 IP 集合（含服务器 IP 由调用方补）
func (d *EasytierDeviceDAO) UsedIPs() (map[string]bool, error) {
	devices, err := d.List()
	if err != nil {
		return nil, err
	}
	used := make(map[string]bool, len(devices))
	for _, dev := range devices {
		used[dev.VirtualIP] = true
	}
	return used, nil
}

// CountDevices 设备总数
func (d *EasytierDeviceDAO) CountDevices() (int64, error) {
	return d.Count(nil)
}

// RevokeIP 把虚拟 IP 写入吊销墓碑表：墓碑 IP 永不再分配（防旧客户端配置借复用 IP
// 获得新设备组的放行）。幂等：已存在则无操作。
func (d *EasytierDeviceDAO) RevokeIP(ip string) error {
	return d.db.FirstOrCreate(&models.EasytierRevokedIP{VirtualIP: ip}, models.EasytierRevokedIP{VirtualIP: ip}).Error
}

// RevokedIPs 返回全部吊销墓碑 IP 集合（设备创建分配虚拟 IP 时须排除）
func (d *EasytierDeviceDAO) RevokedIPs() (map[string]bool, error) {
	rows := []models.EasytierRevokedIP{}
	if err := d.db.Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(rows))
	for _, r := range rows {
		out[r.VirtualIP] = true
	}
	return out, nil
}

// ClearAdmin 把现任管理员设备的管理员标记清掉并降回默认网络组（转移管理员时用）；
// 其他仅靠组别归属管理员组的普通设备不受影响。
func (d *EasytierDeviceDAO) ClearAdmin() error {
	return d.db.Model(&models.EasytierDevice{}).Where("is_admin = ?", true).
		Updates(map[string]interface{}{
			"is_admin":   false,
			"group_name": models.EasytierGroupDefault,
		}).Error
}

// NormalizeAdminGroup 修正管理员设备的组别归属（管理员设备恒属管理员网络组）。
// 仅在管理员标记与组别不一致时更新；不做历史数据迁移，存量管理员设备在
// 渲染层同样按管理员组处理（easytier.EffectiveGroupOf）。
func (d *EasytierDeviceDAO) NormalizeAdminGroup() error {
	return d.db.Model(&models.EasytierDevice{}).
		Where("is_admin = ? AND (group_name IS NULL OR group_name <> ?)", true, models.EasytierGroupAdmin).
		Update("group_name", models.EasytierGroupAdmin).Error
}

// EasytierGroupDAO 管理 easytier_groups 网络组表（内置 default/admin + 自定义组）。
type EasytierGroupDAO struct {
	BaseDAO[models.EasytierGroup]
}

func NewEasytierGroupDAO(db *gorm.DB) *EasytierGroupDAO {
	return &EasytierGroupDAO{BaseDAO: *NewBaseDAO[models.EasytierGroup](db)}
}

// List 按 sort_order/id 列出全部网络组
func (d *EasytierGroupDAO) List() ([]models.EasytierGroup, error) {
	groups := []models.EasytierGroup{}
	err := d.db.Order("sort_order asc, id asc").Find(&groups).Error
	return groups, err
}

// GetByName 按组名取网络组，不存在返回 gorm.ErrRecordNotFound
func (d *EasytierGroupDAO) GetByName(name string) (*models.EasytierGroup, error) {
	var group models.EasytierGroup
	err := d.db.Where("name = ?", name).First(&group).Error
	return &group, err
}

// Count 按组名统计成员设备数（删除网络组前的引用保护）
func (d *EasytierGroupDAO) CountMembers(name string) (int64, error) {
	var count int64
	err := d.db.Model(&models.EasytierDevice{}).Where("group_name = ?", name).Count(&count).Error
	return count, err
}

// GetBySubscribeToken 按组订阅令牌查网络组（订阅下发免登录用，token 为空不命中）
func (d *EasytierGroupDAO) GetBySubscribeToken(token string) (*models.EasytierGroup, error) {
	var group models.EasytierGroup
	if token == "" {
		return nil, gorm.ErrRecordNotFound
	}
	err := d.db.Where("subscribe_token = ?", token).First(&group).Error
	return &group, err
}

// SetSubscribeToken 写入/轮换组订阅令牌
func (d *EasytierGroupDAO) SetSubscribeToken(id int, token string) error {
	return d.db.Model(&models.EasytierGroup{}).Where("id = ?", id).Update("subscribe_token", token).Error
}

// MemberNames 返回组内成员设备名（按虚拟 IP 顺序）
func (d *EasytierGroupDAO) MemberNames(name string) ([]string, error) {
	names := []string{}
	err := d.db.Model(&models.EasytierDevice{}).Where("group_name = ?", name).Order("virtual_ip asc").Pluck("name", &names).Error
	return names, err
}

// RenameMembers 改组名时把成员设备的 group_name 一并迁移（调用方需在事务里调用才有原子性，
// 当前 d.db 已是带事务的连接时行为同样成立）
func (d *EasytierGroupDAO) RenameMembers(oldName, newName string) error {
	return d.db.Model(&models.EasytierDevice{}).Where("group_name = ?", oldName).Update("group_name", newName).Error
}

// GetByRoomID 取房间托管网络组（room_id 匹配），不存在返回 gorm.ErrRecordNotFound
func (d *EasytierGroupDAO) GetByRoomID(roomID int) (*models.EasytierGroup, error) {
	var group models.EasytierGroup
	err := d.db.Where("room_id = ?", roomID).First(&group).Error
	return &group, err
}
