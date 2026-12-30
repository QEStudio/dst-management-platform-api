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

func (d *EasytierSettingDAO) initDefault() {
	count, err := d.Count(nil)
	if err != nil {
		panic("数据库初始化失败: " + err.Error())
	}
	if count == 0 {
		setting := models.EasytierSetting{
			Enabled: true,
			// 接入端口初值取启动时环境 SERVER_PORT（面板设置保存后以库里的为准，优先于环境）
			ListenPort:    easytier.DefaultListenPortFromEnv(),
			VirtualIP:     easytier.DefaultVirtualIP,
			NetworkName:   easytier.DefaultNetworkName,
			TCPPorts:      easytier.DefaultTCPPorts,
			UDPPorts:      easytier.DefaultUDPPorts,
			AdminTCPPorts: easytier.DefaultAdminTCPPorts,
			AdminUDPPorts: easytier.DefaultAdminUDPPorts,
			RpcPortal:     easytier.DefaultRPCPortal,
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
