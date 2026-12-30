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
			ListenPort:  easytier.DefaultListenPortFromEnv(),
			VirtualIP:   easytier.DefaultVirtualIP,
			NetworkName: easytier.DefaultNetworkName,
			TCPPorts:    easytier.DefaultTCPPorts,
			UDPPorts:    easytier.DefaultUDPPorts,
			RpcPortal:   easytier.DefaultRPCPortal,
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
	return &EasytierDeviceDAO{BaseDAO: *NewBaseDAO[models.EasytierDevice](db)}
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

// ClearAdmin 把所有设备的管理员标记清掉（转移管理员时用）
func (d *EasytierDeviceDAO) ClearAdmin() error {
	return d.db.Model(&models.EasytierDevice{}).Where("is_admin = ?", true).
		Update("is_admin", false).Error
}
