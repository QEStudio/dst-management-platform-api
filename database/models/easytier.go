package models

import "time"

// 网络组常量（与 easytier 核心包保持一致，落库值只认这两个）
const (
	EasytierGroupDefault = "default"
	EasytierGroupAdmin   = "admin"
)

// EasytierSetting 是 EasyTier Hub 服务器的单行设置（全表只保留一行，DAO 初始化时补默认值）。
// 网络密钥不在库里：单独存放在数据目录 easytier/.secret（0600），与 server/start.sh 一致。
type EasytierSetting struct {
	ID            int       `gorm:"primaryKey;not null;column:id" json:"id"`
	Enabled       bool      `gorm:"column:enabled;default:true" json:"enabled"` // 面板启动时是否自动拉起服务器
	ListenPort    int       `gorm:"column:listen_port;default:11010" json:"listenPort"`
	VirtualIP     string    `gorm:"column:virtual_ip;default:10.144.144.1" json:"virtualIP"`
	NetworkName   string    `gorm:"column:network_name;default:easylan" json:"networkName"`
	TCPPorts      string    `gorm:"column:tcp_ports;default:22,80,443,8080" json:"tcpPorts"`            // 默认网络组 TCP 放行
	UDPPorts      string    `gorm:"column:udp_ports;default:53" json:"udpPorts"`                        // 默认网络组 UDP 放行
	AdminTCPPorts string    `gorm:"column:admin_tcp_ports;default:22,80,443,8080" json:"adminTcpPorts"` // 管理员网络组 TCP 放行
	AdminUDPPorts string    `gorm:"column:admin_udp_ports;default:53" json:"adminUdpPorts"`             // 管理员网络组 UDP 放行
	CorePath      string    `gorm:"column:core_path" json:"corePath"`                                   // 空则自动探测 easytier-core
	RpcPortal     string    `gorm:"column:rpc_portal;default:127.0.0.1:15888" json:"rpcPortal"`
	CreatedAt     time.Time `gorm:"column:created_at" json:"createdAt"`
	UpdatedAt     time.Time `gorm:"column:updated_at" json:"updatedAt"`
}

func (EasytierSetting) TableName() string {
	return "easytier_settings"
}

// EasytierDevice 是面板登记的一台接入设备（一个虚拟 IP）。
// 第一个注册的设备 IsAdmin=true，是唯一允许经隧道访问 DMP 管理口的设备；
// Group 决定设备所属网络组（default 默认组 / admin 管理员组），两组分别
// 有独立放行端口并在 ACL 里按设备 IP 隔离；Enabled=false 的设备在 ACL 里
// 被最高优先级整机 DROP。
type EasytierDevice struct {
	ID         int        `gorm:"primaryKey;not null;column:id" json:"id"`
	Name       string     `gorm:"column:name" json:"name"`
	VirtualIP  string     `gorm:"column:virtual_ip;uniqueIndex" json:"virtualIP"`
	IsAdmin    bool       `gorm:"column:is_admin;default:false" json:"isAdmin"`
	Group      string     `gorm:"column:group_name;default:default" json:"group"` // 网络组 default/admin
	Enabled    bool       `gorm:"column:enabled;default:true" json:"enabled"`
	Remark     string     `gorm:"column:remark" json:"remark"`
	LastSeenAt *time.Time `gorm:"column:last_seen_at" json:"lastSeenAt"`
	CreatedAt  time.Time  `gorm:"column:created_at" json:"createdAt"`
	UpdatedAt  time.Time  `gorm:"column:updated_at" json:"updatedAt"`
}

func (EasytierDevice) TableName() string {
	return "easytier_devices"
}
