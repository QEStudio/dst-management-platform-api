// Package easytier 是 EasyTier Hub 服务器的集成实现（独立于仓库根目录的
// server/ 目录：渲染逻辑、进程管理都在这里，server/ 只被只读复用其官方
// 二进制与配置模板语义，不修改 server/ 下任何文件）。
//
// 安全模型（强制，不可通过设置放宽）：
//   - no_tun 恒为 true：无特权用户态代理模式，不建 TUN 网卡、不需 root；
//   - flags 与根目录 server/easytier-server.toml 模板一致：不中继、
//     私有模式、禁用 P2P 与各类打洞、禁用 UPnP/IPv6/出口节点；
//   - ACL 三链默认 DROP，forward 链永远没有放行规则，客户端互访必被拦；
//   - 内置防火墙：DMP 管理端口（-bind 端口）从两组放行端口中都雕刻掉，
//     只允许默认管理员设备（面板启动时自动创建）经隧道访问管理口，其余设备
//     即使管理口在放行 TCP 列表里也摸不到；RPC 管理口（回环)
//     永远不进任何放行列表；
//   - 网络组隔离：设备分入若干网络组（内置默认组/管理员组 + 面板自建组），
//     每组各有独立放行端口，ACL 按登记设备的虚拟 IP /32 精确匹配，未登记节点
//     不享有任何组端口；管理员设备恒属管理员网络组（但管理口资格与组别是
//     两回事：组成员只能拿组端口，只有管理员设备能进管理口）；
//   - 被禁用的设备用最高优先级 DROP 规则（Any 协议）整机隔离。
package easytier

import (
	"encoding/binary"
	"fmt"
	"net"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	// DefaultListenPort 对外接入 UDP 端口（与 server/start.sh 默认一致）
	DefaultListenPort = 11010
	// DefaultVirtualIP 服务器虚拟 IP
	DefaultVirtualIP = "10.144.144.1"
	// DefaultNetworkName 默认网络名
	DefaultNetworkName = "easylan"
	// DefaultTCPPorts 普通（默认）网络组默认放行端口：出厂不预置任何服务端口，
	// 由管理员在面板里按需设置（空列表=不放行，渲染层不产出该组规则）
	DefaultTCPPorts = ""
	// DefaultUDPPorts 普通（默认）网络组默认 UDP 放行端口：同上，默认空
	DefaultUDPPorts = ""
	// DefaultAdminTCPPorts 管理员网络组默认 TCP 放行：全部端口（1-65535），
	// 渲染时雕刻掉保护端口（管理口/RPC/接入/WG），管理口实际访问仍靠管理员
	// 设备专属规则，故"全部"不等于把管理面摊给整组
	DefaultAdminTCPPorts = "1-65535"
	// DefaultAdminUDPPorts 管理员网络组默认 UDP 放行：全部端口（同上，接入/WG
	// 端口在渲染时雕刻）
	DefaultAdminUDPPorts = "1-65535"
	// DefaultRPCPortal 本地管理口，只允许回环地址
	DefaultRPCPortal = "127.0.0.1:15888"
	// ExitSocks5Portal 代理组出口的本地 SOCKS5 门户（四位数惯用端口 1080）：Hub 监听回环口，
	// 流量经隧道从代理组客户端的真实网络出去（加速服务器侧 steamcmd/资源下载）
	ExitSocks5Portal = "127.0.0.1:1080"
	// NoTunPseudoIP 无 TUN 用户态代理栈的伪源地址（与 server/start.sh 的渲染适配一致）
	NoTunPseudoIP = "192.88.99.254"

	// PriorityDisabledDrop 禁用设备整机 DROP 的优先级（数值越大越先匹配）
	PriorityDisabledDrop = 3000
	// PriorityMgmtAllow 管理员设备访问管理口的放行优先级，高于通用放行规则
	PriorityMgmtAllow = 2000
	// PriorityAdminGroupAllow 网络组端口放行优先级基数（管理员组），其余组按渲染顺序每组递减 10
	PriorityAdminGroupAllow = 1500
	// PriorityPing 已启用登记设备 ping 服务器的优先级，低于全部组规则
	PriorityPing = 900
	// PriorityExitProxy 代理出口 SOCKS 栈的出/入站放行优先级：高于兜底 DROP(1001)
	// 与 ping，低于网络组放行基数；目标/源被限定在伪地址栈与服务器自身（见 aclSection）
	PriorityExitProxy = 1200
	// PriorityUdpWhitelistBuiltin easytier-core 内置 udp_whitelist 规则的优先级（核心固定 1000）：
	// 该规则以任意源放行 UDP 端口并集，压在它之下的组隔离都会被它绕过（实测未登记设备可达任意组 UDP 端口），
	// 因此组放行规则之下的兜底 DROP 必须排在它上面（见 PriorityCatchAllDrop）。
	PriorityUdpWhitelistBuiltin = 1000
	// PriorityCatchAllDrop 兜底 DROP 的优先级：高于内置 udp_whitelist(1000)、低于全部网络组放行规则；
	// 组放行规则按渲染顺序递减时不得跌破它（跌破即被兜底误杀，渲染时直接报错）。
	PriorityCatchAllDrop = PriorityUdpWhitelistBuiltin + 1
)

// 网络组常量（设备归组，决定其可访问的服务器端口集合）
const (
	GroupDefault = "default" // 默认（通用）网络组：自动包含全部房间组端口，不含基础服务
	GroupAdmin   = "admin"   // 管理员网络组：全部非保护端口
	GroupProxy   = "proxy"   // 代理网络组：成员客户端充当出口节点，为服务器侧下载提供跳板
)

// NormalizeGroup 把任意输入归一化为合法网络组名：合法组名模式内原样保留
// （含 admin 与自定义组名），空/非法模式一律按默认网络组。
// 注意：这里只做字符归一化，组是否存在由 service 层查库校验。
func NormalizeGroup(g string) string {
	g = strings.TrimSpace(g)
	if ValidGroupName(g) {
		return g
	}
	return GroupDefault
}

// groupNameRe 网络组名：小写字母开头，只允许小写字母/数字/连字符/下划线，
// 32 字符内（组名会拼进 ACL 规则名，字符集收紧避免渲染歧义）。
var groupNameRe = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

// ValidGroupName 判断字符串是否是合法网络组名。
func ValidGroupName(name string) bool {
	return groupNameRe.MatchString(name)
}

// ValidateGroupName 校验网络组名合法性，错误信息供面板直接展示。
func ValidateGroupName(name string) error {
	if !ValidGroupName(strings.TrimSpace(name)) {
		return fmt.Errorf("网络组名只允许小写字母开头，可含小写字母、数字、连字符、下划线（不超过 32 字符）")
	}
	return nil
}

// Group 是一个网络组的渲染视图（端口为已规范化的端口项列表）。
type Group struct {
	Name     string
	TCPPorts []string
	UDPPorts []string
	RoomID   int   // >0 为房间托管组（room-<id>），其端口为该房间世界端口
	RoomIDs  []int // 自定义组显式关联的房间 ID：渲染时并入这些房间组的端口（"可查询/可访问的房间"）
}

// ListenPortFromEnv 读取启动环境里的 SERVER_PORT：合法返回其值，未设置/不合法返回 0。
// 平台分配端口（如 simpfun 实例，UDP 接入与 TCP 面板同号不同协议共存）时以此为准：
// 面板接入端口模式为 env（自动）时每次启动都按它生效，manual（手动）时忽略它、以保存值为准。
func ListenPortFromEnv() int {
	if v := strings.TrimSpace(os.Getenv("SERVER_PORT")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 1 && n <= 65535 {
			return n
		}
	}
	return 0
}

// DefaultListenPortFromEnv 返回接入监听端口的环境默认值：优先取 SERVER_PORT，
// 非法或未设置时回退到 11010。仅用于新建设置行时的初值。
func DefaultListenPortFromEnv() int {
	if p := ListenPortFromEnv(); p > 0 {
		return p
	}
	return DefaultListenPort
}

var networkNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
var networkSecretRe = regexp.MustCompile(`^[A-Za-z0-9._-]{8,128}$`)

// Device 是渲染 ACL 时需要的接入设备视图（由 service 层从数据库模型转换）。
type Device struct {
	ID        int // 登记 ID：WireGuard 门户具名客户端名（dmp-<id>）由此派生，稳定不随改名变化
	Name      string
	VirtualIP string
	IsAdmin   bool   // 第一个注册的设备，唯一可经隧道访问管理口的设备
	Group     string // 所属网络组：GroupDefault / GroupAdmin（IsAdmin 时恒为管理员组）
	Enabled   bool
	// Secret 设备独有接入密钥（Hub 名册 peer_secrets 的条目）：仅启用设备进名册，
	// 禁用/删除即移出名册，Hub 重启后该设备连握手都建不起来（吊销的密码学层）。
	Secret string
}

// Settings 是落库的 EasyTier 服务器设置（不含密钥，密钥单独存放在运行时目录）。
type Settings struct {
	Enabled    bool
	ListenPort int
	VirtualIP  string
	// VirtualPrefixLen 虚拟网段前缀长度：24 ≈ 253 台、20 ≈ 4094 台、16 ≈ 6.5 万台；0 按 24（老设置兼容）
	VirtualPrefixLen int
	NetworkName      string
	TCPPorts         []string // 默认网络组已规范化的端口项："22" 或 "8000-9000"
	UDPPorts         []string
	AdminTCPPorts    []string // 管理员网络组端口项
	AdminUDPPorts    []string
	CorePath         string // 可选：easytier-core 显式路径，空则自动探测
	RpcPortal        string // 强制回环地址
	// WireGuard 门户（可选，默认关；见 wg.go）。WgPrivateKey 不落库：
	// 由 Manager 从运行时目录的 .wgkey 读入后注入渲染，文件权限 0600。
	WgEnabled    bool
	WgPort       int
	WgPrivateKey string
	// ExitNodes 代理组启用设备的虚拟 IP 列表：Hub 据此把本地 SOCKS5 门户流量
	// 经隧道送往出口客户端；为空则不渲染 exit_nodes/socks5_proxy
	ExitNodes []string
	// ExitSocks5Portal 本地 SOCKS5 门户地址（回环），ExitNodes 非空时渲染（空则回退 ExitSocks5Portal 常量）
	ExitSocks5Portal string
}

// Config 是完整渲染输入：设置 + 密钥 + 管理口端口 + 设备列表。
type Config struct {
	Settings
	NetworkSecret string
	MgmtPort      int // DMP 自身监听端口（-bind），<=0 表示未知/不雕刻
	Devices       []Device
	Groups        []Group // 网络组列表（内置组 + 自定义组）；为空时按 Settings 的历史双组端口合成默认/管理员组
}

// ParsePorts 解析逗号分隔的端口列表（单端口或 a-b 范围），并去重保序。
// 空输入合法，返回空列表：语义是"不放行任何端口"（普通组出厂即为空）。
// 渲染层对空有效列表不产出 ACL 规则，绝不会生成"空 ports = 放行全部"的规则。
func ParsePorts(input string) ([]string, error) {
	parts := strings.Split(input, ",")
	seen := map[string]bool{}
	out := []string{}
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if err := validatePortItem(p); err != nil {
			return nil, err
		}
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out, nil
}

func validatePortItem(p string) error {
	if lo, hi, ok := splitPortRange(p); ok {
		if lo < 1 || hi > 65535 || lo > hi {
			return fmt.Errorf("端口范围 %q 不合法（须为 1-65535 且下界不大于上界）", p)
		}
		return nil
	}
	n, err := strconv.Atoi(p)
	if err != nil || n < 1 || n > 65535 {
		return fmt.Errorf("端口 %q 不合法（须为 1-65535 的整数或 a-b 范围）", p)
	}
	return nil
}

func splitPortRange(p string) (lo, hi int, ok bool) {
	parts := strings.Split(p, "-")
	if len(parts) != 2 {
		return 0, 0, false
	}
	lo, err1 := strconv.Atoi(strings.TrimSpace(parts[0]))
	hi, err2 := strconv.Atoi(strings.TrimSpace(parts[1]))
	if err1 != nil || err2 != nil {
		return 0, 0, false
	}
	return lo, hi, true
}

// PortsString 把端口项列表拼回逗号分隔字符串（入库与 CLI 参数共用）。
func PortsString(ports []string) string { return strings.Join(ports, ",") }

// PortContains 判断端口是否被列表中的单端口或范围覆盖。
func PortContains(ports []string, port int) bool {
	for _, p := range ports {
		if lo, hi, ok := splitPortRange(p); ok {
			if port >= lo && port <= hi {
				return true
			}
			continue
		}
		if n, err := strconv.Atoi(p); err == nil && n == port {
			return true
		}
	}
	return false
}

// RemovePort 从端口列表中雕刻掉指定端口：范围内命中时把范围拆成两侧继续保留。
func RemovePort(ports []string, port int) []string {
	out := []string{}
	for _, p := range ports {
		if lo, hi, ok := splitPortRange(p); ok {
			switch {
			case port < lo || port > hi:
				out = append(out, p)
			case lo == hi:
				// 单点范围被雕刻掉，不保留
			case port == lo:
				out = append(out, strconv.Itoa(lo+1)+"-"+strconv.Itoa(hi))
			case port == hi:
				out = append(out, strconv.Itoa(lo)+"-"+strconv.Itoa(hi-1))
			default:
				out = append(out,
					strconv.Itoa(lo)+"-"+strconv.Itoa(port-1),
					strconv.Itoa(port+1)+"-"+strconv.Itoa(hi))
			}
			continue
		}
		if n, err := strconv.Atoi(p); err == nil && n == port {
			continue
		}
		out = append(out, p)
	}
	return out
}

// DefaultPrefixLen 默认虚拟网段前缀长度（/24 ≈ 253 台）。前缀越小网段越大：
// /20 ≈ 4094 台、/16 ≈ 65534 台——地址不够时在面板设置里改大网段（改小前缀）即可，
// 已登记设备的 IP 仍在新网段内、客户端配置里的掩码随订阅重新下发。
const DefaultPrefixLen = 24

// NormalizePrefixLen 把 0（未设置/老库）归一为默认 /24。
func NormalizePrefixLen(p int) int {
	if p <= 0 {
		return DefaultPrefixLen
	}
	return p
}

// PrefixLen 返回本设置的虚拟网段前缀长度（0 按 DefaultPrefixLen）。
func (s Settings) PrefixLen() int { return NormalizePrefixLen(s.VirtualPrefixLen) }

// AddressCapacity 某前缀长度下可分配给接入设备的地址数（去掉网络地址、广播地址与服务器虚拟 IP）。
func AddressCapacity(prefixLen int) int {
	p := NormalizePrefixLen(prefixLen)
	if p < 8 || p > 30 {
		return 0
	}
	return (1 << (32 - p)) - 3
}

// SubnetOfPrefix 由服务器虚拟 IP 与前缀长度推导客户端虚拟网段（如 10.144.144.1 + /16 → 10.144.0.0/16）。
func SubnetOfPrefix(ipStr string, prefixLen int) (string, error) {
	ip := net.ParseIP(ipStr)
	if ip == nil || ip.To4() == nil {
		return "", fmt.Errorf("虚拟 IP %q 不是合法的 IPv4 地址", ipStr)
	}
	p := NormalizePrefixLen(prefixLen)
	if p < 8 || p > 30 {
		return "", fmt.Errorf("虚拟网段前缀长度 /%d 不合法（允许 8-30）", p)
	}
	_, ipnet, err := net.ParseCIDR(fmt.Sprintf("%s/%d", ip.To4().String(), p))
	if err != nil {
		return "", fmt.Errorf("推导虚拟网段失败: %w", err)
	}
	return ipnet.String(), nil
}

// SubnetOf 由服务器虚拟 IP 推导客户端虚拟网段（默认 /24，与出厂模板一致）。
func SubnetOf(ipStr string) (string, error) { return SubnetOfPrefix(ipStr, DefaultPrefixLen) }

// ContainsIP 判断 ip 是否落在 CIDR 网段内。
func ContainsIP(subnet, ipStr string) bool {
	_, ipnet, err := net.ParseCIDR(subnet)
	if err != nil {
		return false
	}
	ip := net.ParseIP(ipStr)
	return ip != nil && ipnet.Contains(ip)
}

// NextFreeIPPrefix 在虚拟网段内分配下一个空闲地址：从服务器 IP 的下一个地址起顺次寻找，
// 绕回时从网段首个可用地址开始；跳过网络地址、广播地址、服务器 IP 与已用地址。
// 大网段下已登记设备的地址不变、新设备从服务器地址之后依次排布。
func NextFreeIPPrefix(serverIP string, prefixLen int, used map[string]bool) (string, error) {
	ip := net.ParseIP(serverIP)
	if ip == nil || ip.To4() == nil {
		return "", fmt.Errorf("虚拟 IP %q 不是合法的 IPv4 地址", serverIP)
	}
	subnet, err := SubnetOfPrefix(serverIP, prefixLen)
	if err != nil {
		return "", err
	}
	_, ipnet, _ := net.ParseCIDR(subnet)
	base := binary.BigEndian.Uint32([]byte(ipnet.IP.To4()))
	size := uint32(1) << (32 - NormalizePrefixLen(prefixLen))
	server := binary.BigEndian.Uint32([]byte(ip.To4()))
	used[serverIP] = true
	start := server - base + 1
	for pass := 0; pass < 2; pass++ {
		from, to := start, size-1 // [from, to) 内不含广播偏移 size-1
		if pass == 1 {
			from, to = 1, start
		}
		for off := from; off < to; off++ {
			cand := net.IP([]byte{byte((base + off) >> 24), byte((base + off) >> 16), byte((base + off) >> 8), byte(base + off)}).String()
			if !used[cand] {
				return cand, nil
			}
		}
	}
	return "", fmt.Errorf("虚拟网段 %s 已没有空闲地址（容量 %d 台，可在设置里改大网段）", subnet, AddressCapacity(prefixLen))
}

// NextFreeIP 在默认 /24 虚拟网段内分配下一个空闲地址（从服务器 IP 后顺次寻找）。
func NextFreeIP(serverIP string, used map[string]bool) (string, error) {
	return NextFreeIPPrefix(serverIP, DefaultPrefixLen, used)
}

// RPCPort 从 RPCPortal（host:port）里取端口号，取不到返回 0。
func RPCPort(portal string) int {
	_, portStr, err := net.SplitHostPort(portal)
	if err != nil {
		return 0
	}
	n, _ := strconv.Atoi(portStr)
	return n
}

// ValidateSettings 校验进入渲染前的设置（service 层在保存前调用）。
// 强制项：回环 RPC、禁放行 RPC 端口与接入监听端口、管理口不禁止填入（自动雕刻）。
func ValidateSettings(s Settings, mgmtPort int) error {
	if s.ListenPort < 1 || s.ListenPort > 65535 {
		return fmt.Errorf("接入监听端口 %d 不合法（须为 1-65535）", s.ListenPort)
	}
	if _, err := SubnetOfPrefix(s.VirtualIP, s.PrefixLen()); err != nil {
		return err
	}
	if ip := net.ParseIP(s.VirtualIP).To4(); ip != nil {
		if ip[3] == 0 || ip[3] == 255 {
			return fmt.Errorf("服务器虚拟 IP 不能是网段的网络地址或广播地址")
		}
	}
	if !networkNameRe.MatchString(s.NetworkName) {
		return fmt.Errorf("网络名只允许字母、数字、点、下划线、连字符（不超过 64 字符）")
	}
	// RPC 只允许回环：强制项，管理口不允许暴露到隧道/公网
	host, _, err := net.SplitHostPort(s.RpcPortal)
	if err != nil {
		return fmt.Errorf("RPC 管理地址 %q 格式错误（应为 host:port）", s.RpcPortal)
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("RPC 管理地址只允许回环地址（当前为 %s）", host)
	}
	rpcPort := RPCPort(s.RpcPortal)
	if rpcPort < 1 || rpcPort > 65535 {
		return fmt.Errorf("RPC 管理端口不合法")
	}
	portGroups := []struct {
		label string
		list  []string
		udp   bool
		admin bool // 管理员组允许全端口（含保护端口项），渲染时雕刻
	}{
		{"默认网络组 TCP", s.TCPPorts, false, false},
		{"默认网络组 UDP", s.UDPPorts, true, false},
		{"管理员网络组 TCP", s.AdminTCPPorts, false, true},
		{"管理员网络组 UDP", s.AdminUDPPorts, true, true},
	}
	for _, g := range portGroups {
		list := []string{}
		if len(g.list) > 0 {
			list = g.list
		}
		if g.admin {
			if err := validatePortListItems(g.label, list); err != nil {
				return err
			}
			continue
		}
		if err := validatePortList(g.label, list, rpcPort, s.ListenPort, g.udp); err != nil {
			return err
		}
	}
	// WireGuard 门户端口：启用时必须是独立 UDP 号码（不能与隧道监听同号），
	// 且不能出现在任何组的 UDP 放行列表里（那是给隧道内服务用的端口空间）。
	if s.WgEnabled {
		wgPort := s.EffectiveWgPort()
		if wgPort < 1 || wgPort > 65535 {
			return fmt.Errorf("WireGuard 门户端口 %d 不合法（接入端口为 %d 时自动派生会溢出，请显式指定门户端口）", wgPort, s.ListenPort)
		}
		if wgPort == s.ListenPort {
			return fmt.Errorf("WireGuard 门户端口 %d 与 EasyTier 接入端口不能相同（UDP 监听不能共用一个号码）", wgPort)
		}
		for _, g := range portGroups {
			if g.admin {
				continue // 管理员组全端口含 WG 口，渲染时雕刻
			}
			if g.udp && PortContains(g.list, wgPort) {
				return fmt.Errorf("WireGuard 门户端口 %d 不允许出现在%s放行列表里", wgPort, g.label)
			}
		}
	}
	// 管理口与 RPC 同端口时无法区分（DMP -bind 撞上 RPC 端口），渲染层不会生成管理放行规则。
	_ = mgmtPort
	return nil
}

// RoomPortConflict 检查房间世界端口（UDP）与 EasyTier 侧的占用冲突，返回冲突端口与原因（无冲突返回 0,""）：
//   - 保留端口：接入监听、RPC 管理口、WG 门户、面板管理口（号码相同即冲突）
//   - 其它房间组已占用的世界端口（excludeRoomID 为房间更新时排除自身）
//   - 通用组/自定义组手填的非饥荒服务端口（该端口已被组网当作别的服务开放）
//
// 管理员组（全端口）与代理组跳过：前者语义上本就放行一切，后者不承载入站服务。
func RoomPortConflict(ports []int, listenPort, rpcPort, wgPort, mgmtPort int, groups []Group, excludeRoomID int) (int, string) {
	reserved := map[int]string{}
	if listenPort >= 1 && listenPort <= 65535 {
		reserved[listenPort] = "是 EasyTier 接入监听端口"
	}
	if rpcPort >= 1 && rpcPort <= 65535 {
		reserved[rpcPort] = "是 EasyTier RPC 管理端口"
	}
	if wgPort >= 1 && wgPort <= 65535 {
		reserved[wgPort] = "是 WireGuard 门户端口"
	}
	if mgmtPort >= 1 && mgmtPort <= 65535 {
		reserved[mgmtPort] = "是面板管理端口"
	}
	for _, p := range ports {
		if p <= 0 {
			continue
		}
		if why, ok := reserved[p]; ok {
			return p, why
		}
	}
	for _, p := range ports {
		if p <= 0 {
			continue
		}
		for _, g := range groups {
			if g.Name == GroupAdmin || g.Name == GroupProxy {
				continue
			}
			if !PortContains(g.UDPPorts, p) {
				continue
			}
			switch {
			case g.RoomID > 0 && g.RoomID != excludeRoomID:
				return p, "已被其它房间组 " + g.Name + " 占用"
			case g.RoomID > 0:
				continue // 自身房间组，更新场景正常
			case g.Name == GroupDefault:
				return p, "已在 EasyTier 通用组中作为非饥荒服务端口开放"
			default:
				return p, "已在 EasyTier 网络组 " + g.Name + " 中作为非饥荒服务端口开放"
			}
		}
	}
	return 0, ""
}

// ValidateGroupPorts 校验一个网络组的 TCP/UDP 放行端口：逐项合法（允许为空，
// 空表示该组不放行）、
// RPC 管理端口不许出现在任何组列表里、接入监听端口不许作为 UDP 服务端口。
// label 用于错误信息定位（如“网络组 game 的 TCP”）。
func ValidateGroupPorts(label string, tcpPorts, udpPorts []string, listenPort, rpcPort, wgPort int) error {
	return ValidateGroupPortsEx(label, tcpPorts, udpPorts, listenPort, rpcPort, wgPort, false)
}

// ValidateGroupPortsEx 同 ValidateGroupPorts；allowProtected=true（仅管理员组）时
// 保护端口（RPC/接入/WG）允许出现在列表里（如全端口 1-65535），渲染时统一雕刻，
// 保存校验放行但实际路由永不放行。其余组维持硬禁令。
func ValidateGroupPortsEx(label string, tcpPorts, udpPorts []string, listenPort, rpcPort, wgPort int, allowProtected bool) error {
	if allowProtected {
		if err := validatePortListItems(label+" TCP", tcpPorts); err != nil {
			return err
		}
		return validatePortListItems(label+" UDP", udpPorts)
	}
	if err := validatePortList(label+" TCP", tcpPorts, rpcPort, listenPort, false); err != nil {
		return err
	}
	if wgPort >= 1 && wgPort <= 65535 && PortContains(udpPorts, wgPort) {
		return fmt.Errorf("WireGuard 门户端口 %d 不允许出现在%s UDP 放行列表里", wgPort, label)
	}
	return validatePortList(label+" UDP", udpPorts, rpcPort, listenPort, true)
}

func validatePortListItems(label string, list []string) error {
	for _, p := range list {
		if err := validatePortItem(p); err != nil {
			return err
		}
	}
	return nil
}

func validatePortList(label string, list []string, rpcPort, listenPort int, udp bool) error {
	// 空列表合法：表示该组不放行任何端口（渲染层对空有效列表不产出规则，
	// 不会生成"空 ports = 放行全部"的 ACL 规则）
	for _, p := range list {
		if err := validatePortItem(p); err != nil {
			return err
		}
		if PortContains([]string{p}, rpcPort) {
			return fmt.Errorf("RPC 管理端口 %d 不允许出现在%s放行列表里", rpcPort, label)
		}
		if udp && PortContains([]string{p}, listenPort) {
			return fmt.Errorf("接入监听端口 %d 是隧道入口，不允许同时作为%s放行服务端口", listenPort, label)
		}
	}
	return nil
}

// ValidateSecret 校验网络密钥字符集与长度（与 server/start.sh 的允许字符一致）。
func ValidateSecret(secret string) error {
	if !networkSecretRe.MatchString(secret) {
		return fmt.Errorf("网络密钥只允许字母、数字、点、下划线、连字符（8-128 字符）")
	}
	return nil
}

// carveMgmt 从一组放行端口中雕刻掉管理口（DMP -bind 端口）：管理口在任何
// 网络组都只能走管理员设备的专属规则。管理口与 RPC 同端口时也雕刻
// （双保险：普通设备既进不了管理口，也找不到 RPC）。
func (c Config) carveMgmt(ports []string) []string {
	if c.MgmtPort < 1 || c.MgmtPort > 65535 {
		return ports
	}
	return RemovePort(ports, c.MgmtPort)
}

// OrderedGroups 返回渲染顺序的网络组列表：管理员组最先（组规则优先级最高），
// 其次默认组，其余自定义组按名称。c.Groups 为空时按 Settings 的历史双组
// 端口合成（直接构造 Config 的旧调用方/测试口径）。
func (c Config) OrderedGroups() []Group {
	groups := c.Groups
	if len(groups) == 0 {
		groups = []Group{
			{Name: GroupDefault, TCPPorts: c.TCPPorts, UDPPorts: c.UDPPorts},
			{Name: GroupAdmin, TCPPorts: c.AdminTCPPorts, UDPPorts: c.AdminUDPPorts},
		}
	}
	ordered := make([]Group, 0, len(groups))
	used := make([]bool, len(groups))
	pick := func(name string) {
		for i, g := range groups {
			if !used[i] && g.Name == name {
				ordered = append(ordered, g)
				used[i] = true
				break
			}
		}
	}
	pick(GroupAdmin)
	pick(GroupDefault)
	rest := []Group{}
	for i, g := range groups {
		if !used[i] {
			rest = append(rest, g)
		}
	}
	// 自定义组按名称排序，保证渲染结果稳定可 diff
	for i := 0; i < len(rest); i++ {
		for j := i + 1; j < len(rest); j++ {
			if rest[j].Name < rest[i].Name {
				rest[i], rest[j] = rest[j], rest[i]
			}
		}
	}
	return append(ordered, rest...)
}

// carveProtected 雕刻保护端口：RPC 管理口（回环绑定，隧道内永不放行）、
// EasyTier 接入监听端口（UDP 面，隧道入口不是服务）、WireGuard 门户端口（UDP）。
// 管理员组的"全部端口"与各组渲染共用这一道雕刻，校验放行也不漏。
func (c Config) carveProtected(tcpPorts, udpPorts []string) ([]string, []string) {
	if rpc := RPCPort(c.RpcPortal); rpc >= 1 && rpc <= 65535 {
		tcpPorts = RemovePort(tcpPorts, rpc)
		udpPorts = RemovePort(udpPorts, rpc)
	}
	if c.ListenPort >= 1 && c.ListenPort <= 65535 {
		udpPorts = RemovePort(udpPorts, c.ListenPort)
	}
	if c.WgEnabled {
		if wg := c.EffectiveWgPort(); wg >= 1 && wg <= 65535 {
			udpPorts = RemovePort(udpPorts, wg)
		}
	}
	return tcpPorts, udpPorts
}

// EffectiveGroupPorts 返回指定网络组雕刻之后的实际放行端口；组不存在时返回空列表。
// 动态并入规则（渲染时求值，房间增删/改端口即时跟随）：
//   - 通用组（default）：自身端口 ∪ 全部房间托管组端口 —— 可访问所有房间，
//     但管理口仍被雕刻、RPC/接入等保护端口永不放行（不可访问基础服务）；
//   - 自定义组：自身端口 ∪ 其 RoomIDs 关联房间的端口；
//   - 管理员组：自身端口（默认全端口）∪ 全部房间端口（全端口时并集无变化）。
func (c Config) EffectiveGroupPorts(name string) (tcpPorts, udpPorts []string) {
	groups := c.OrderedGroups()
	var target *Group
	for i := range groups {
		if groups[i].Name == name {
			target = &groups[i]
			break
		}
	}
	if target == nil {
		return []string{}, []string{}
	}
	tcpPorts = append([]string{}, target.TCPPorts...)
	udpPorts = append([]string{}, target.UDPPorts...)
	mergeRoom := func(room Group) {
		for _, p := range room.TCPPorts {
			if !PortContains(tcpPorts, portItemFirst(p)) && !containsPortItem(tcpPorts, p) {
				tcpPorts = append(tcpPorts, p)
			}
		}
		for _, p := range room.UDPPorts {
			if !containsPortItem(udpPorts, p) {
				udpPorts = append(udpPorts, p)
			}
		}
	}
	for _, g := range groups {
		if g.RoomID <= 0 || g.Name == target.Name {
			continue
		}
		switch {
		case name == GroupDefault || name == GroupAdmin:
			mergeRoom(g)
		case containsInt(target.RoomIDs, g.RoomID):
			mergeRoom(g)
		}
	}
	tcpPorts, udpPorts = c.carveMgmt(tcpPorts), c.carveMgmt(udpPorts)
	return c.carveProtected(tcpPorts, udpPorts)
}

func containsPortItem(list []string, item string) bool {
	for _, p := range list {
		if p == item {
			return true
		}
	}
	return false
}

func containsInt(list []int, v int) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// portItemFirst 返回端口项的下界（单端口即自身，范围取下界），仅用于并集去重近似。
func portItemFirst(item string) int {
	if lo, _, ok := splitPortRange(item); ok {
		return lo
	}
	n, _ := strconv.Atoi(item)
	return n
}

// EffectivePorts 返回雕刻后的默认网络组放行端口（旧称通用放行，保留供现有调用方）。
func (c Config) EffectivePorts() (tcpPorts, udpPorts []string) {
	return c.EffectiveGroupPorts(GroupDefault)
}

// EffectiveAdminPorts 返回雕刻后的管理员网络组放行端口。管理员组未配置时
// 返回空列表（调用方 buildConfig 已按默认组兜底，这里不做隐式放行）。
func (c Config) EffectiveAdminPorts() (tcpPorts, udpPorts []string) {
	return c.EffectiveGroupPorts(GroupAdmin)
}

// EffectiveTCPPorts 返回全部网络组雕刻后 TCP 端口的并集（兜底 DROP 规则用）。
func (c Config) EffectiveTCPPorts() []string {
	seen := map[string]bool{}
	out := []string{}
	for _, g := range c.OrderedGroups() {
		tcpPorts, _ := c.EffectiveGroupPorts(g.Name)
		for _, p := range tcpPorts {
			if !seen[p] {
				seen[p] = true
				out = append(out, p)
			}
		}
	}
	return out
}

// EffectiveUDPPorts 返回全部网络组雕刻后 UDP 端口的并集（server.toml 的
// udp_whitelist 与 CLI 的 whitelist set-udp 都作用于整个代理，只能用并集）。
func (c Config) EffectiveUDPPorts() []string {
	seen := map[string]bool{}
	out := []string{}
	for _, g := range c.OrderedGroups() {
		_, udpPorts := c.EffectiveGroupPorts(g.Name)
		for _, p := range udpPorts {
			if !seen[p] {
				seen[p] = true
				out = append(out, p)
			}
		}
	}
	return out
}

// EffectiveGroupOf 返回一台设备实际所属的网络组：管理员设备恒属管理员网络组，
// 其余按登记组别（空/非法组名按默认网络组，自定义组名原样保留）。
func EffectiveGroupOf(d Device) string {
	if d.IsAdmin {
		return GroupAdmin
	}
	return NormalizeGroup(d.Group)
}

// AdminDevice 返回管理员设备（第一个注册的设备），没有时返回 nil。
func (c Config) AdminDevice() *Device {
	for i := range c.Devices {
		if c.Devices[i].IsAdmin && c.Devices[i].Enabled {
			return &c.Devices[i]
		}
	}
	return nil
}

// HasMgmtRule 判断是否渲染"管理员设备 -> 管理口"规则。
func (c Config) HasMgmtRule() bool {
	if c.MgmtPort < 1 || c.MgmtPort > 65535 {
		return false
	}
	if c.MgmtPort == RPCPort(c.RpcPortal) {
		return false // 管理口撞 RPC：整体关闭隧道管理访问，优先保证 RPC 不暴露
	}
	return c.AdminDevice() != nil
}

func tomlPorts(ports []string) string {
	quoted := make([]string, 0, len(ports))
	for _, p := range ports {
		quoted = append(quoted, strconv.Quote(p))
	}
	return strings.Join(quoted, ", ")
}

func cidr32(ip string) string { return ip + "/32" }

// RenderConfig 按强制模板渲染完整服务器配置。
// 与 server/start.sh 的差异仅在：no_tun 恒 true（并烘焙其无 TUN 渲染适配：
// 出站回复规则去掉 source_ports、源地址补用户态代理伪地址），以及内置防火墙
// 与网络组隔离的附加规则（管理口仅管理员设备、双组端口按设备 /32 隔离、
// 禁用设备整机 DROP）。
func RenderConfig(c Config) (string, error) {
	subnet, err := SubnetOfPrefix(c.VirtualIP, c.PrefixLen())
	if err != nil {
		return "", err
	}
	if err := ValidateSecret(c.NetworkSecret); err != nil {
		return "", err
	}
	if c.WgEnabled {
		if err := ValidateWgSettings(c.Settings); err != nil {
			return "", err
		}
		wgPort := c.EffectiveWgPort()
		for _, g := range c.OrderedGroups() {
			if g.Name == GroupAdmin {
				continue // 管理员组全端口含 WG 口，渲染时由 carveProtected 雕刻
			}
			if PortContains(g.UDPPorts, wgPort) {
				return "", fmt.Errorf("WireGuard 门户端口 %d 不允许出现在网络组 %s 的 UDP 放行列表里", wgPort, g.Name)
			}
		}
	}
	server32 := cidr32(c.VirtualIP)
	admin := c.AdminDevice()
	var b strings.Builder

	b.WriteString("# EasyTier v2.7.2 — 服务器（Hub）配置（DMP 面板集成渲染，强制模板）\n")
	b.WriteString("# 本文件由 DMP 启动时从设置渲染生成，不要手工编辑：改设置请在管理面板里改。\n")
	b.WriteString("# 拓扑：仅 client -> server，不能 client -> client，不做任何转发。\n")
	b.WriteString("# 强制项：no_tun=true、回环 RPC 管理口、Forward 链无放行规则，\n")
	b.WriteString("# 管理口只对第一个注册的设备（管理员设备）放行；各网络组端口按设备 /32 隔离；禁用设备被整机 DROP。\n")
	b.WriteString("hostname = \"easytier-server\"\n")
	b.WriteString("instance_name = \"easytier-server\"\n")
	fmt.Fprintf(&b, "ipv4 = %s\n", strconv.Quote(c.VirtualIP))
	fmt.Fprintf(&b, "listeners = [\"udp://0.0.0.0:%d\"]\n", c.ListenPort)
	fmt.Fprintf(&b, "udp_whitelist = [%s]\n", tomlPorts(c.EffectiveUDPPorts()))
	// 代理组出口：Hub 把回环 SOCKS5 门户流量送往代理组客户端的虚拟 IP（出口节点）。
	// 仅当存在启用中的代理设备时渲染；门户本身零额外暴露（回环绑定，面板下载经它出网）。
	if len(c.ExitNodes) > 0 {
		quoted := make([]string, 0, len(c.ExitNodes))
		for _, ip := range c.ExitNodes {
			quoted = append(quoted, strconv.Quote(ip))
		}
		fmt.Fprintf(&b, "exit_nodes = [%s]\n", strings.Join(quoted, ", "))
		portal := c.ExitSocks5Portal
		if portal == "" {
			portal = ExitSocks5Portal
		}
		fmt.Fprintf(&b, "socks5_proxy = %s\n", strconv.Quote("socks5://"+portal))
	}
	b.WriteString("\n[network_identity]\n")
	fmt.Fprintf(&b, "network_name = %s\n", strconv.Quote(c.NetworkName))
	fmt.Fprintf(&b, "network_secret = %s\n", strconv.Quote(c.NetworkSecret))
	// 每设备密钥名册（fork 设备模式）：启用设备的虚拟 IP -> 设备密钥。
	// Hub 在 Noise 握手时按客户端自报的虚拟 IP 选密钥互证，未登记/已吊销设备
	// 根本建不起隧道。名册为空时不渲染该键，Hub 回退共享密钥身份（无启用设备可接）。
	if roster, err := rosterLine(c.Devices); err != nil {
		return "", err
	} else if roster != "" {
		fmt.Fprintf(&b, "peer_secrets = { %s }\n", roster)
	}
	b.WriteString("\n[secure_mode]\n")
	b.WriteString("enabled = true\n")
	b.WriteString("\n[flags]\n")
	b.WriteString("# no_tun 强制 true：无特权用户态代理，不建 TUN 网卡、不需要 root\n")
	b.WriteString("no_tun = true\n")
	b.WriteString("private_mode = true\n")
	b.WriteString("disable_relay_data = true\n")
	b.WriteString("relay_network_whitelist = \"\"\n")
	b.WriteString("relay_all_peer_rpc = false\n")
	b.WriteString("enable_exit_node = false\n")
	b.WriteString("proxy_forward_by_system = false\n")
	b.WriteString("enable_udp_broadcast_relay = false\n")
	b.WriteString("disable_p2p = true\n")
	b.WriteString("p2p_only = false\n")
	b.WriteString("disable_udp_hole_punching = true\n")
	b.WriteString("disable_tcp_hole_punching = true\n")
	b.WriteString("disable_sym_hole_punching = true\n")
	b.WriteString("disable_upnp = true\n")
	b.WriteString("enable_ipv6 = false\n")
	b.WriteString("default_protocol = \"udp\"\n")

	portalText, err := wgPortalSection(c)
	if err != nil {
		return "", err
	}
	b.WriteString(portalText)

	aclText, err := aclSection(c, subnet, server32, admin)
	if err != nil {
		return "", err
	}
	b.WriteString(aclText)
	return b.String(), nil
}

// RenderClientToml 渲染一台接入设备的客户端配置（订阅链接下发与面板下载共用同一模板）：
// 玩家保存为 client.toml 后以管理员权限运行 easytier-core -c client.toml 即可入网。
// bind_device=false 必备：客户端 TUN 起来后按 TUN 网卡绑定拨号会够不着 Hub（实测）。
func RenderClientToml(hostname, ipv4WithPrefix, networkName, networkSecret, peerURI string) string {
	return RenderClientTomlEx(hostname, ipv4WithPrefix, networkName, networkSecret, peerURI, false)
}

// RenderClientTomlEx 同 RenderClientToml；exitNode=true（代理组设备）时在本机
// 客户端开启出口节点能力：服务器侧经 Hub SOCKS5 门户发往互联网的流量从本机出网。
func RenderClientTomlEx(hostname, ipv4WithPrefix, networkName, networkSecret, peerURI string, exitNode bool) string {
	var b strings.Builder
	b.WriteString("# DMP 面板生成：easytier-core -c client.toml 即可入网（需管理员权限开启 TUN）\n")
	fmt.Fprintf(&b, "hostname = %s\n", strconv.Quote(hostname))
	fmt.Fprintf(&b, "ipv4 = %s\n", strconv.Quote(ipv4WithPrefix))
	b.WriteString("\n[network_identity]\n")
	fmt.Fprintf(&b, "network_name = %s\n", strconv.Quote(networkName))
	fmt.Fprintf(&b, "network_secret = %s\n", strconv.Quote(networkSecret))
	b.WriteString("\n[[peer]]\n")
	fmt.Fprintf(&b, "uri = %s\n", strconv.Quote(peerURI))
	b.WriteString("\n[flags]\nbind_device = false\n")
	if exitNode {
		b.WriteString("# 代理组：充当出口节点，服务器侧下载流量经本机出网（需本机可直连互联网）\n")
		b.WriteString("enable_exit_node = true\n")
	}
	// 设备模式必须走 Noise 安全握手（secure_mode），且密钥为本机独有设备密钥
	b.WriteString("\n[secure_mode]\nenabled = true\n")
	return b.String()
}

// rosterLine 把启用设备的接入密钥渲染成 Hub 名册（IP -> 密钥），按 IP 排序保证稳定输出。
// 未启用设备不进名册（禁用即吊销到握手层）；密钥不合法时直接报错，绝不静默跳过。
func rosterLine(devices []Device) (string, error) {
	enabled := []Device{}
	for _, d := range devices {
		if !d.Enabled {
			continue
		}
		if strings.TrimSpace(d.Secret) == "" {
			continue
		}
		if err := ValidateSecret(d.Secret); err != nil {
			return "", fmt.Errorf("设备 %s 的接入密钥不合法: %w", d.VirtualIP, err)
		}
		enabled = append(enabled, d)
	}
	for i := 0; i < len(enabled); i++ {
		for j := i + 1; j < len(enabled); j++ {
			if enabled[j].VirtualIP < enabled[i].VirtualIP {
				enabled[i], enabled[j] = enabled[j], enabled[i]
			}
		}
	}
	parts := make([]string, 0, len(enabled))
	for _, d := range enabled {
		parts = append(parts, fmt.Sprintf("%s = %s", strconv.Quote(d.VirtualIP), strconv.Quote(d.Secret)))
	}
	return strings.Join(parts, ", "), nil
}

// effectiveSecret 返回管理员设备实际接入用的密钥（设备独有密钥优先、未生成时回退共享密钥）。
func effectiveSecret(c Config, d *Device) string {
	if d != nil && strings.TrimSpace(d.Secret) != "" {
		return d.Secret
	}
	return c.NetworkSecret
}

// RenderAdminJoinInfo 渲染管理员接入信息文件内容（写入数据目录 easytier/admin-join.txt）。
// 管理员照此文件把 easytier-core 客户端接入本组网，即得到管理员设备身份：
// 访问管理员网络组端口，经隧道访问 DMP 管理面板（mgmtPort）。文件含网络密钥，
// 只能落在运行时目录（0600）。普通玩家走默认网络组，用各自的连接参数，不使用本文件。
func RenderAdminJoinInfo(c Config) string {
	admin := c.AdminDevice()
	adminSecret := effectiveSecret(c, admin)
	adminTCP, adminUDP := c.EffectiveAdminPorts()
	var b strings.Builder
	b.WriteString("# EasyTier 管理员接入信息（面板自动生成，请勿手工修改；含网络密钥，妥善保管，勿外传）\n")
	fmt.Fprintf(&b, "# 生成时间: %s\n", time.Now().Format("2006-01-02 15:04:05"))
	b.WriteString("# 用途：管理员设备接入后访问管理员网络组端口，并经隧道打开管理面板。普通玩家使用默认网络组的连接参数，不使用本文件。\n\n")

	if admin != nil {
		fmt.Fprintf(&b, "管理员设备: %s\n", admin.Name)
		fmt.Fprintf(&b, "管理员设备虚拟IP: %s\n", admin.VirtualIP)
	} else {
		b.WriteString("管理员设备: 尚未登记（在管理面板登记第一台设备后，本文件会自动写入其接入信息）\n")
		b.WriteString("管理员设备虚拟IP: -\n")
	}
	fmt.Fprintf(&b, "服务器虚拟IP: %s\n", c.VirtualIP)
	if c.MgmtPort >= 1 && c.MgmtPort <= 65535 {
		fmt.Fprintf(&b, "管理面板地址（先接入组网，再在浏览器打开）: http://%s:%d\n", c.VirtualIP, c.MgmtPort)
	} else {
		b.WriteString("管理面板地址（先接入组网，再在浏览器打开）: http://" + c.VirtualIP + ":<面板-bind端口>\n")
	}
	fmt.Fprintf(&b, "管理员网络组端口(TCP): %s\n", PortsString(adminTCP))
	fmt.Fprintf(&b, "管理员网络组端口(UDP): %s\n", PortsString(adminUDP))
	b.WriteString("\n# ---- 组网加入参数 ----\n")
	fmt.Fprintf(&b, "网络名: %s\n", c.NetworkName)
	fmt.Fprintf(&b, "管理员设备密钥: %s\n", adminSecret)
	b.WriteString("# 注意：新客户端不用全网共享密钥接入，必须用各自的设备密钥（管理员用上面这一把）；共享网络密钥仅 Hub 内部保留，不下发。\n")
	peer := fmt.Sprintf("udp://<服务器公网IP或域名>:%d", c.ListenPort)
	fmt.Fprintf(&b, "加入地址(peer): %s（把尖括号内替换为服务器公网 IP 或域名）\n", peer)

	b.WriteString("\n# ---- 客户端配置（保存为 client.toml 后 easytier-core -c client.toml 即可）----\n")
	b.WriteString("hostname = \"easytier-admin\"\n")
	if admin != nil {
		fmt.Fprintf(&b, "ipv4 = %s\n", strconv.Quote(admin.VirtualIP))
	}
	b.WriteString("listeners = []\n")
	b.WriteString("[network_identity]\n")
	fmt.Fprintf(&b, "network_name = %s\n", strconv.Quote(c.NetworkName))
	fmt.Fprintf(&b, "network_secret = %s\n", strconv.Quote(adminSecret))
	b.WriteString("[secure_mode]\nenabled = true\n")
	b.WriteString("[[peer]]\n")
	fmt.Fprintf(&b, "uri = %s\n", strconv.Quote(peer))
	b.WriteString("[flags]\n")
	b.WriteString("no_tun = false\n")
	b.WriteString("private_mode = true\n")
	b.WriteString("disable_relay_data = true\n")
	b.WriteString("disable_p2p = true\n")
	b.WriteString("enable_ipv6 = false\n")
	b.WriteString("bind_device = false\n")
	b.WriteString("default_protocol = \"udp\"\n")
	b.WriteString("# 说明：管理员端使用 TUN 接入才能直接打开上面的管理面板地址（建 TUN 通常需要管理员/root 权限）；服务器端是强制无 TUN，与客户端模式无关。\n")
	if admin != nil {
		b.WriteString("\n# ---- 命令行等价写法 ----\n")
		fmt.Fprintf(&b, "easytier-core --ipv4 %s --network-name %s --network-secret %s --peer %s\n", admin.VirtualIP, c.NetworkName, adminSecret, peer)
	}
	return b.String()
}

// RenderACL 返回可直接喂 easytier-cli acl set 的 ACL 段（与 acl-apply.sh 的提取结果一致）。
func RenderACL(c Config) (string, error) {
	full, err := RenderConfig(c)
	if err != nil {
		return "", err
	}
	idx := strings.Index(full, "[[acl.acl_v1.chains]]")
	// 启用 WG 门户时 ACL 段前面还有网络组声明（acl_v1.group），一并下发给核心
	if gIdx := strings.Index(full, "[acl.acl_v1.group]"); gIdx >= 0 && (idx < 0 || gIdx < idx) {
		idx = gIdx
	}
	if idx < 0 {
		return "", fmt.Errorf("渲染结果缺少 ACL 段")
	}
	return full[idx:], nil
}

// enabledGroupDevices 返回某网络组里已启用的登记设备（管理员设备按其归属计入管理员组）。
func enabledGroupDevices(devices []Device, group string) []Device {
	out := []Device{}
	for _, d := range devices {
		if d.Enabled && EffectiveGroupOf(d) == group {
			out = append(out, d)
		}
	}
	return out
}

// enabledDevices 返回全部已启用登记设备。
func enabledDevices(devices []Device) []Device {
	out := []Device{}
	for _, d := range devices {
		if d.Enabled {
			out = append(out, d)
		}
	}
	return out
}

// ipList 把设备虚拟 IP 列表渲染成 TOML 的带引号 CIDR 列表文本（无设备返回空串）。
func ipList(devices []Device) string {
	parts := make([]string, 0, len(devices))
	for _, d := range devices {
		parts = append(parts, strconv.Quote(cidr32(d.VirtualIP)))
	}
	return strings.Join(parts, ", ")
}

func aclSection(c Config, subnet string, server32 string, admin *Device) (string, error) {
	var b strings.Builder
	// subnet 参数保留（调用方按服务器虚拟 IP 推导），组隔离后不再用网段做源地址。
	_ = subnet
	disabled := []Device{}
	for _, d := range c.Devices {
		if !d.Enabled {
			disabled = append(disabled, d)
		}
	}
	allEnabled := enabledDevices(c.Devices)
	allIPs := ipList(allEnabled)
	groups := c.OrderedGroups()

	// WireGuard 门户客户端的组归属必须先在 ACL 里声明组名（核心校验：未声明组无法归组），
	// 声明密钥由网络密钥派生；未启用门户时不产出任何声明，不影响纯 EasyTier 部署。
	if c.WgEnabled {
		declares := make([]string, 0, len(groups))
		for _, g := range groups {
			declares = append(declares, fmt.Sprintf("{ group_name = %s, group_secret = %s }", strconv.Quote(g.Name), strconv.Quote(WgGroupSecret(c.NetworkSecret, g.Name))))
		}
		fmt.Fprintf(&b, "\n[acl.acl_v1.group]\ndeclares = [\n  %s,\n]\n", strings.Join(declares, ",\n  "))
	}

	// ---- Inbound ----
	b.WriteString("\n# ---- ACL ----\n")
	b.WriteString("# protocol: 1=TCP 2=UDP 3=ICMP 5=Any ; action: 1=Allow 2=Drop\n")
	b.WriteString("# chain_type: 1=Inbound（发往本机） 2=Outbound（本机发出） 3=Forward（过路转发）\n")
	b.WriteString("# 优先级数值越大越先匹配（easytier-core acl processor 按 priority 降序判定）。\n")
	b.WriteString("[[acl.acl_v1.chains]]\nname = \"inbound\"\nchain_type = 1\nenabled = true\ndefault_action = 2\n")

	// 禁用设备整机 DROP（最高优先级，先于一切放行规则）
	for _, d := range disabled {
		fmt.Fprintf(&b, `
[[acl.acl_v1.chains.rules]]
name = "deny-disabled-device-in-%s"
priority = %d
enabled = true
protocol = 5
source_ips = [%s]
destination_ips = [%s]
action = 2
`, sanitizeRuleName(d.VirtualIP), PriorityDisabledDrop, strconv.Quote(cidr32(d.VirtualIP)), strconv.Quote(server32))
	}

	// 管理员设备 -> 管理口（TCP，仅此一台设备；管理员网络组成员不因此获得管理口访问）
	if c.HasMgmtRule() && admin != nil {
		fmt.Fprintf(&b, `
[[acl.acl_v1.chains.rules]]
name = "allow-admin-to-mgmt"
priority = %d
enabled = true
protocol = 1
ports = [%s]
source_ips = [%s]
destination_ips = [%s]
action = 1
stateful = true
`, PriorityMgmtAllow, strconv.Quote(strconv.Itoa(c.MgmtPort)), strconv.Quote(cidr32(admin.VirtualIP)), strconv.Quote(server32))
	}

	// 各网络组 -> 本组端口（源地址只含该组已启用登记设备的 /32；组间源集合互不重叠，
	// 优先级只用于排序展示与 ACL 统计区分）。管理员组居首取最高组基数 1500，
	// 其余组按渲染顺序每组递减 step（默认 10，组多时收窄，但最低组放行优先级
	// 不得跌破兜底 DROP 的 PriorityCatchAllDrop，否则兜底会反压组规则）；ping 固定在组规则之下。
	step := 10
	if n := len(groups); n > 1 && step*(n-1) > PriorityAdminGroupAllow-PriorityCatchAllDrop-9 {
		step = (PriorityAdminGroupAllow - PriorityCatchAllDrop - 9) / (n - 1)
		if step < 2 || PriorityAdminGroupAllow-step*(n-1)-1 <= PriorityCatchAllDrop {
			return "", fmt.Errorf("网络组数量过多（%d 组），无法分配高于兜底 DROP 优先级的组放行规则", n)
		}
	}
	for i, g := range groups {
		members := enabledGroupDevices(c.Devices, g.Name)
		if len(members) == 0 {
			continue
		}
		memberIPs := ipList(members)
		gName := sanitizeRuleName(g.Name)
		base := PriorityAdminGroupAllow - i*step
		gTCP, gUDP := c.EffectiveGroupPorts(g.Name)
		if len(gTCP) > 0 {
			fmt.Fprintf(&b, `
[[acl.acl_v1.chains.rules]]
name = "allow-%s-group-to-server-tcp"
priority = %d
enabled = true
protocol = 1
ports = [%s]
source_ips = [%s]
destination_ips = [%s]
action = 1
stateful = true
`, gName, base, tomlPorts(gTCP), memberIPs, strconv.Quote(server32))
		}
		if len(gUDP) > 0 {
			fmt.Fprintf(&b, `
[[acl.acl_v1.chains.rules]]
name = "allow-%s-group-to-server-udp"
priority = %d
enabled = true
protocol = 2
ports = [%s]
source_ips = [%s]
destination_ips = [%s]
action = 1
stateful = true
`, gName, base-1, tomlPorts(gUDP), memberIPs, strconv.Quote(server32))
		}
	}

	// 兜底 DROP：内置 udp_whitelist 规则（优先级 1000）以任意源放行 UDP 端口并集，
	// 未登记/跨组设备的 UDP 包若没被组规则匹配会穿过它直达服务（实测泄漏）。
	// 在它之上（1001）放一条按并集端口的 DROP：组放行规则先匹配放行，未命中者到此丢弃。
	// TCP 同理对称放置（并集已雕刻管理口，不影响管理员设备访问管理口的 2000 放行）。
	if udpUnion := c.EffectiveUDPPorts(); len(udpUnion) > 0 {
		fmt.Fprintf(&b, `
[[acl.acl_v1.chains.rules]]
name = "deny-udp-not-allowed"
priority = %d
enabled = true
protocol = 2
ports = [%s]
action = 2
`, PriorityCatchAllDrop, tomlPorts(udpUnion))
	}
	if tcpUnion := c.EffectiveTCPPorts(); len(tcpUnion) > 0 {
		fmt.Fprintf(&b, `
[[acl.acl_v1.chains.rules]]
name = "deny-tcp-not-allowed"
priority = %d
enabled = true
protocol = 1
ports = [%s]
action = 2
`, PriorityCatchAllDrop, tomlPorts(tcpUnion))
	}

	// 代理出口回程：出口节点送回的互联网应答（源为互联网 IP、目的为无 TUN 伪地址栈）
	// 不匹配任何组规则且会被兜底 DROP 误杀；仅放行目的为伪地址栈的包——该地址在
	// 操作系统上没有监听服务，只被 Hub 进程内的 SOCKS 代理栈消费，不构成新的暴露面。
	if len(c.ExitNodes) > 0 {
		fmt.Fprintf(&b, `
[[acl.acl_v1.chains.rules]]
name = "allow-exit-reply-to-proxy-stack"
priority = %d
enabled = true
protocol = 5
destination_ips = [%s]
action = 1
stateful = true
`, PriorityExitProxy, strconv.Quote(NoTunPseudoIP+"/32"))
	}

	// ping 服务器：仅已启用登记设备（全组共用）
	if len(allEnabled) > 0 {
		fmt.Fprintf(&b, `
[[acl.acl_v1.chains.rules]]
name = "allow-client-ping-server"
priority = %d
enabled = true
protocol = 3
source_ips = [%s]
destination_ips = [%s]
action = 1
`, PriorityPing, allIPs, strconv.Quote(server32))
	}

	// ---- Outbound ----
	b.WriteString(`
[[acl.acl_v1.chains]]
name = "outbound"
chain_type = 2
enabled = true
default_action = 2
`)
	// 无 TUN 适配（与 server/start.sh 一致）：回复规则不写 source_ports，
	// 源地址补用户态代理栈伪地址；否则回复流量会被默认 DROP（实测）。
	replySrc := strconv.Quote(server32) + ", " + strconv.Quote(NoTunPseudoIP+"/32")
	for _, d := range disabled {
		fmt.Fprintf(&b, `
[[acl.acl_v1.chains.rules]]
name = "deny-disabled-device-out-%s"
priority = %d
enabled = true
protocol = 5
source_ips = [%s]
destination_ips = [%s]
action = 2
`, sanitizeRuleName(d.VirtualIP), PriorityDisabledDrop, replySrc, strconv.Quote(cidr32(d.VirtualIP)))
	}
	if c.HasMgmtRule() && admin != nil {
		fmt.Fprintf(&b, `
[[acl.acl_v1.chains.rules]]
name = "allow-mgmt-reply-to-admin"
priority = %d
enabled = true
protocol = 1
source_ips = [%s]
destination_ips = [%s]
action = 1
`, PriorityMgmtAllow, replySrc, strconv.Quote(cidr32(admin.VirtualIP)))
	}
	// 回复规则与入站组一一对应（基数同上、回复比入站高 1）；最后 ping。
	for i, g := range groups {
		members := enabledGroupDevices(c.Devices, g.Name)
		if len(members) == 0 {
			continue
		}
		memberIPs := ipList(members)
		gName := sanitizeRuleName(g.Name)
		base := PriorityAdminGroupAllow - i*10
		gTCP, gUDP := c.EffectiveGroupPorts(g.Name)
		if len(gTCP) > 0 {
			fmt.Fprintf(&b, `
[[acl.acl_v1.chains.rules]]
name = "allow-%s-group-tcp-reply"
priority = %d
enabled = true
protocol = 1
source_ips = [%s]
destination_ips = [%s]
action = 1
`, gName, base+1, replySrc, memberIPs)
		}
		if len(gUDP) > 0 {
			fmt.Fprintf(&b, `
[[acl.acl_v1.chains.rules]]
name = "allow-%s-group-udp-reply"
priority = %d
enabled = true
protocol = 2
source_ips = [%s]
destination_ips = [%s]
action = 1
`, gName, base, replySrc, memberIPs)
		}
	}
	if len(allEnabled) > 0 {
		fmt.Fprintf(&b, `
[[acl.acl_v1.chains.rules]]
name = "allow-server-ping-reply"
priority = %d
enabled = true
protocol = 3
source_ips = [%s]
destination_ips = [%s]
action = 1
`, PriorityPing+1, replySrc, allIPs)
	}
	// 代理出口去程：本机 SOCKS 栈（伪地址/服务器虚拟 IP 为源）发往互联网的包经隧道
	// 送往出口节点，目的地址是互联网 IP、不匹配任何以成员 /32 为目的的回复规则。
	// 仅本机进程经回环 SOCKS 门户能产生此类包，故放行到任何目的地址。
	if len(c.ExitNodes) > 0 {
		fmt.Fprintf(&b, `
[[acl.acl_v1.chains.rules]]
name = "allow-proxy-stack-to-exit"
priority = %d
enabled = true
protocol = 5
source_ips = [%s]
action = 1
stateful = true
`, PriorityExitProxy, replySrc)
	}

	// ---- Forward：永远默认 DROP 且无任何规则 ----
	b.WriteString(`
# Forward 默认 DROP 且无任何放行规则：客户端<->客户端经服务器中转必被拦。
[[acl.acl_v1.chains]]
name = "forward"
chain_type = 3
enabled = true
default_action = 2
`)
	return b.String(), nil
}

func sanitizeRuleName(s string) string {
	r := strings.NewReplacer(".", "-", "/", "-")
	return r.Replace(s)
}
