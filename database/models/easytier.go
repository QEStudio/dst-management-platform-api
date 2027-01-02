package models

import "time"

// 网络组常量（与 easytier 核心包保持一致）：default/admin 是内置组（不可删改名），
// 其余组为面板里自建的自定义网络组，名字自由（小写字母开头）。
const (
	EasytierGroupDefault = "default"
	EasytierGroupAdmin   = "admin"
	EasytierGroupProxy   = "proxy"
)

// 接入端口模式：env=自动跟随启动环境变量 SERVER_PORT（平台分配端口场景，覆盖保存值）；
// manual=手动指定，以面板保存的 listen_port 为准（默认，老库兼容）。
const (
	EasytierListenPortManual = "manual"
	EasytierListenPortEnv    = "env"
)

// EasytierGroup 是一个网络组：组名 + 本组放行端口（TCP/UDP 各一份，
// 逗号分隔的端口/范围字符串，与 easytier_settings 的端口列同格式）。
// 设备按 group_name 归组，只能访问本组端口；内置组 default/admin 各自的
// 端口列与 easytier_settings 的历史列互为镜像（service 层双向同步），
// 老库首启时从 setting 列种子化生成两行内置组。
type EasytierGroup struct {
	ID   int    `gorm:"primaryKey;not null;column:id" json:"id"`
	Name string `gorm:"column:name;uniqueIndex" json:"name"`
	// 端口列不设 gorm 默认：空字符串是合法值（不放行），带 default 会被 GORM
	// 当作零值省略并回落到数据库默认值，悄悄变成放行一堆端口
	TCPPorts  string `gorm:"column:tcp_ports" json:"tcpPorts"`
	UDPPorts  string `gorm:"column:udp_ports" json:"udpPorts"`
	Builtin   bool   `gorm:"column:builtin;default:false" json:"builtin"` // 内置组：不可删、不可改名
	Remark    string `gorm:"column:remark;default:" json:"remark"`        // 备注/来源说明（如所属房间名）
	RoomID    int    `gorm:"column:room_id;default:0" json:"roomID"`      // 房间托管组标记：>0 表示由 DMP 房间自动同步（房间创建/更新时建组开放世界端口，删除时自动移除），面板不可删/改名
	RoomIDs   string `gorm:"column:room_ids" json:"roomIDs"`              // 逗号分隔的房间 ID（自定义组显式关联的可访问房间，渲染时并入对应房间组端口；空=不关联任何房间）
	SortOrder int    `gorm:"column:sort_order;default:0" json:"sortOrder"`
	// SubscribeToken 组订阅令牌：凭此 token 可经 /v3/easytier/subscribe-group/<token>
	// 拉取本组全部启用设备的 WireGuard 服务器行（v2rayN 订阅格式）；组级凭证，
	// 持有者等同拿到组内每台设备的客户端私钥，只应发给可信成员；json 不外泄
	SubscribeToken string    `gorm:"column:subscribe_token;uniqueIndex" json:"-"`
	CreatedAt      time.Time `gorm:"column:created_at" json:"createdAt"`
	UpdatedAt      time.Time `gorm:"column:updated_at" json:"updatedAt"`
}

func (EasytierGroup) TableName() string {
	return "easytier_groups"
}

// EasytierSetting 是 EasyTier Hub 服务器的单行设置（全表只保留一行，DAO 初始化时补默认值）。
// 网络密钥不在库里：单独存放在数据目录 easytier/.secret（0600），与 server/start.sh 一致。
type EasytierSetting struct {
	ID         int  `gorm:"primaryKey;not null;column:id" json:"id"`
	Enabled    bool `gorm:"column:enabled;default:true" json:"enabled"` // 面板启动时是否自动拉起服务器
	ListenPort int  `gorm:"column:listen_port;default:11010" json:"listenPort"`
	// ListenPortMode 接入端口模式：env=自动（SERVER_PORT 环境变量优先），manual/fallback=手动指定（本列保存值）
	ListenPortMode string `gorm:"column:listen_port_mode;default:manual" json:"listenPortMode"`
	VirtualIP      string `gorm:"column:virtual_ip;default:10.144.144.1" json:"virtualIP"`
	// VirtualPrefixLen 虚拟网段前缀长度（24≈253 台 / 20≈4094 台 / 16≈6.5 万台），改大网段即得更多地址；老库为 0 表示 /24
	VirtualPrefixLen int    `gorm:"column:virtual_prefix_len;default:24" json:"virtualPrefixLen"`
	NetworkName      string `gorm:"column:network_name;default:easylan" json:"networkName"`
	// 端口列同组表：不设 gorm 默认，空字符串合法（不放行），初值由 DAO 显式写入
	TCPPorts      string `gorm:"column:tcp_ports" json:"tcpPorts"`            // 默认网络组 TCP 放行（镜像）
	UDPPorts      string `gorm:"column:udp_ports" json:"udpPorts"`            // 默认网络组 UDP 放行（镜像）
	AdminTCPPorts string `gorm:"column:admin_tcp_ports" json:"adminTcpPorts"` // 管理员网络组 TCP 放行（镜像）
	AdminUDPPorts string `gorm:"column:admin_udp_ports" json:"adminUdpPorts"` // 管理员网络组 UDP 放行（镜像）
	CorePath      string `gorm:"column:core_path" json:"corePath"`            // 空则自动探测 easytier-core
	RpcPortal     string `gorm:"column:rpc_portal;default:127.0.0.1:15888" json:"rpcPortal"`
	// PublicHost 订阅下发时玩家拨入 Hub 的公网地址（IP 或域名，不带端口；端口恒用接入端口）。
	// 空表示按请求解析（?peer= 优先，其次请求 Host）——玩家经内网/转发拉订阅时 Host 不是公网地址，设此项可强制下发公网地址。
	PublicHost string `gorm:"column:public_host" json:"publicHost"`
	// WireGuard 门户（可选，默认关）：标准 WG 客户端的具名接入入口，与 ET 隧道同为 private 网络，
	// 只是换用 WireGuard 协议入网；不提供互联网出口。WgPort=0 表示接入端口+1（相邻号，仍是独立 UDP 监听）
	WgEnabled bool      `gorm:"column:wg_enabled;default:false" json:"wgEnabled"`
	WgPort    int       `gorm:"column:wg_port;default:0" json:"wgPort"`
	CreatedAt time.Time `gorm:"column:created_at" json:"createdAt"`
	UpdatedAt time.Time `gorm:"column:updated_at" json:"updatedAt"`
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
	ID        int    `gorm:"primaryKey;not null;column:id" json:"id"`
	Name      string `gorm:"column:name" json:"name"`
	VirtualIP string `gorm:"column:virtual_ip;uniqueIndex" json:"virtualIP"`
	IsAdmin   bool   `gorm:"column:is_admin;default:false" json:"isAdmin"`
	Group     string `gorm:"column:group_name;default:default" json:"group"` // 网络组 default/admin
	Enabled   bool   `gorm:"column:enabled;default:true" json:"enabled"`
	Remark    string `gorm:"column:remark" json:"remark"`
	// SubscribeToken 订阅令牌：凭此 token 可经 /v3/easytier/subscribe/<token> 拉取
	// 本设备的 client.toml（免面板登录，token 即凭证）；空表示未生成，json 不外泄
	// DeviceSecret 每台设备独有的接入密钥（Hub 名册 peer_secrets 按虚拟 IP 索引）：
	// 客户端以此密钥代替全网共享网络密钥完成 Noise 握手证明，Hub 按名册逐台验证；
	// 吊销单台设备 = 从名册移除并重启 Hub，其握手即建不起来，其他设备零影响。
	// 存量设备该列为空，service 层在渲染/下发时惰性生成补齐。json 不外泄
	DeviceSecret   string     `gorm:"column:device_secret" json:"-"`
	SubscribeToken string     `gorm:"column:subscribe_token;uniqueIndex" json:"-"`
	LastSeenAt     *time.Time `gorm:"column:last_seen_at" json:"lastSeenAt"`
	CreatedAt      time.Time  `gorm:"column:created_at" json:"createdAt"`
	UpdatedAt      time.Time  `gorm:"column:updated_at" json:"updatedAt"`
}

func (EasytierDevice) TableName() string {
	return "easytier_devices"
}

// EasytierRevokedIP 是已删除（吊销）设备的虚拟 IP 墓碑：设备删除后其 IP 不得再次分配
// 给新设备——被吊销客户端手里仍持有旧 IP 的配置（网络密钥全网共享），IP 一旦被复用给
// 其他组的新设备，旧配置即会获得新设备的组放行端口，吊销形同虚设。墓碑只增不删
// （虚拟网段容量由设置的前缀长度决定，/24 时 253 个、/16 时约 6.5 万个）
type EasytierRevokedIP struct {
	ID        int       `gorm:"primaryKey;not null;column:id" json:"id"`
	VirtualIP string    `gorm:"column:virtual_ip;uniqueIndex" json:"virtualIP"`
	CreatedAt time.Time `gorm:"column:created_at" json:"createdAt"`
}

func (EasytierRevokedIP) TableName() string {
	return "easytier_revoked_ips"
}
