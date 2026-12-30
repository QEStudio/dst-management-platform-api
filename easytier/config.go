// Package easytier 是 EasyTier Hub 服务器的集成实现（独立于仓库根目录的
// server/ 目录：渲染逻辑、进程管理都在这里，server/ 只被只读复用其官方
// 二进制与配置模板语义，不修改 server/ 下任何文件）。
//
// 安全模型（强制，不可通过设置放宽）：
//   - no_tun 恒为 true：无特权用户态代理模式，不建 TUN 网卡、不需 root；
//   - flags 与根目录 server/easytier-server.toml 模板一致：不中继、
//     私有模式、禁用 P2P 与各类打洞、禁用 UPnP/IPv6/出口节点；
//   - ACL 三链默认 DROP，forward 链永远没有放行规则，客户端互访必被拦；
//   - 内置防火墙：DMP 管理端口（-bind 端口）从通用放行端口中雕刻掉，
//     只允许第一个注册的设备（管理员设备）经隧道访问管理口，其余设备
//     即使管理口在通用 TCP 列表里也摸不到；RPC 管理口（回环)
//     永远不进任何放行列表；
//   - 被禁用的设备用最高优先级 DROP 规则（Any 协议）整机隔离。
package easytier

import (
	"fmt"
	"net"
	"os"
	"regexp"
	"strconv"
	"strings"
)

const (
	// DefaultListenPort 对外接入 UDP 端口（与 server/start.sh 默认一致）
	DefaultListenPort = 11010
	// DefaultVirtualIP 服务器虚拟 IP
	DefaultVirtualIP = "10.144.144.1"
	// DefaultNetworkName 默认网络名
	DefaultNetworkName = "easylan"
	// DefaultTCPPorts 默认允许客户端访问的服务器 TCP 服务端口
	DefaultTCPPorts = "22,80,443,8080"
	// DefaultUDPPorts 默认允许客户端访问的服务器 UDP 服务端口
	DefaultUDPPorts = "53"
	// DefaultRPCPortal 本地管理口，只允许回环地址
	DefaultRPCPortal = "127.0.0.1:15888"
	// NoTunPseudoIP 无 TUN 用户态代理栈的伪源地址（与 server/start.sh 的渲染适配一致）
	NoTunPseudoIP = "192.88.99.254"

	// PriorityDisabledDrop 禁用设备整机 DROP 的优先级（数值越大越先匹配）
	PriorityDisabledDrop = 3000
	// PriorityMgmtAllow 管理员设备访问管理口的放行优先级，高于通用放行规则
	PriorityMgmtAllow = 2000
)

// DefaultListenPortFromEnv 返回接入监听端口的环境默认值：优先取面板启动环境里的
// SERVER_PORT（容器部署常由平台注入、仅开放这一个端口号，TCP 供面板、UDP 供本组网，
// 协议不同同号共存），非法或未设置时回退到 11010。仅用于新建设置行时的初值，
// 面板里保存过的设置始终优先（见 dao.EasytierSettingDAO.initDefault）。
func DefaultListenPortFromEnv() int {
	if v := strings.TrimSpace(os.Getenv("SERVER_PORT")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 1 && n <= 65535 {
			return n
		}
	}
	return DefaultListenPort
}

var networkNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
var networkSecretRe = regexp.MustCompile(`^[A-Za-z0-9._-]{8,128}$`)

// Device 是渲染 ACL 时需要的接入设备视图（由 service 层从数据库模型转换）。
type Device struct {
	Name      string
	VirtualIP string
	IsAdmin   bool // 第一个注册的设备，唯一可经隧道访问管理口的设备
	Enabled   bool
}

// Settings 是落库的 EasyTier 服务器设置（不含密钥，密钥单独存放在运行时目录）。
type Settings struct {
	Enabled     bool
	ListenPort  int
	VirtualIP   string
	NetworkName string
	TCPPorts    []string // 已规范化的端口项："22" 或 "8000-9000"
	UDPPorts    []string
	CorePath    string // 可选：easytier-core 显式路径，空则自动探测
	RpcPortal   string // 强制回环地址
}

// Config 是完整渲染输入：设置 + 密钥 + 管理口端口 + 设备列表。
type Config struct {
	Settings
	NetworkSecret string
	MgmtPort      int // DMP 自身监听端口（-bind），<=0 表示未知/不雕刻
	Devices       []Device
}

// ParsePorts 解析逗号分隔的端口列表（单端口或 a-b 范围），并去重保序。
// 空列表在 EasyTier ACL 中表示"不限端口"，是最危险的误配，因此空输入直接报错。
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
	if len(out) == 0 {
		return nil, fmt.Errorf("端口列表不能为空（空列表在 ACL 中表示放行全部端口）")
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

// SubnetOf 由服务器虚拟 IP 推导客户端虚拟网段（强制 its /24，与模板默认一致）。
func SubnetOf(ipStr string) (string, error) {
	ip := net.ParseIP(ipStr)
	if ip == nil || ip.To4() == nil {
		return "", fmt.Errorf("虚拟 IP %q 不是合法的 IPv4 地址", ipStr)
	}
	b := ip.To4()
	return fmt.Sprintf("%d.%d.%d.0/24", b[0], b[1], b[2]), nil
}

// NextFreeIP 在虚拟网段内分配下一个空闲地址（从 .2 起，跳过服务器 IP 与已用 IP）。
func NextFreeIP(serverIP string, used map[string]bool) (string, error) {
	ip := net.ParseIP(serverIP)
	if ip == nil || ip.To4() == nil {
		return "", fmt.Errorf("虚拟 IP %q 不是合法的 IPv4 地址", serverIP)
	}
	b := ip.To4()
	used[serverIP] = true
	for host := 2; host <= 254; host++ {
		cand := fmt.Sprintf("%d.%d.%d.%d", b[0], b[1], b[2], host)
		if !used[cand] {
			return cand, nil
		}
	}
	return "", fmt.Errorf("虚拟网段 %d.%d.%d.0/24 已没有空闲地址", b[0], b[1], b[2])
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
	if _, err := SubnetOf(s.VirtualIP); err != nil {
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
	if len(s.TCPPorts) == 0 || len(s.UDPPorts) == 0 {
		return fmt.Errorf("TCP/UDP 放行端口都不能为空（空列表在 ACL 中表示放行全部端口）")
	}
	for _, p := range s.TCPPorts {
		if err := validatePortItem(p); err != nil {
			return err
		}
		if PortContains([]string{p}, rpcPort) {
			return fmt.Errorf("RPC 管理端口 %d 不允许出现在放行列表里", rpcPort)
		}
	}
	for _, p := range s.UDPPorts {
		if err := validatePortItem(p); err != nil {
			return err
		}
		if PortContains([]string{p}, rpcPort) {
			return fmt.Errorf("RPC 管理端口 %d 不允许出现在放行列表里", rpcPort)
		}
		if PortContains([]string{p}, s.ListenPort) {
			return fmt.Errorf("接入监听端口 %d 是隧道入口，不允许同时作为放行服务端口", s.ListenPort)
		}
	}
	// 管理口与 RPC 同端口时无法区分（DMP -bind 撞上 RPC 端口），渲染层不会生成管理放行规则。
	_ = mgmtPort
	return nil
}

// ValidateSecret 校验网络密钥字符集与长度（与 server/start.sh 的允许字符一致）。
func ValidateSecret(secret string) error {
	if !networkSecretRe.MatchString(secret) {
		return fmt.Errorf("网络密钥只允许字母、数字、点、下划线、连字符（8-128 字符）")
	}
	return nil
}

// EffectivePorts 返回雕刻后的通用放行端口：管理口（DMP -bind 端口）
// 从通用列表中去掉，只留给管理员设备规则。管理口与 RPC 同端口时也雕刻
// （双保险：普通设备既进不了管理口，也找不到 RPC）。
func (c Config) EffectivePorts() (tcpPorts, udpPorts []string) {
	tcpPorts, udpPorts = c.TCPPorts, c.UDPPorts
	if c.MgmtPort < 1 || c.MgmtPort > 65535 {
		return tcpPorts, udpPorts
	}
	tcpPorts = RemovePort(tcpPorts, c.MgmtPort)
	udpPorts = RemovePort(udpPorts, c.MgmtPort)
	return tcpPorts, udpPorts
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
// 的两类附加规则（管理口仅管理员设备、禁用设备整机 DROP）。
func RenderConfig(c Config) (string, error) {
	subnet, err := SubnetOf(c.VirtualIP)
	if err != nil {
		return "", err
	}
	if err := ValidateSecret(c.NetworkSecret); err != nil {
		return "", err
	}
	tcpPorts, udpPorts := c.EffectivePorts()
	server32 := cidr32(c.VirtualIP)
	admin := c.AdminDevice()
	var b strings.Builder

	b.WriteString("# EasyTier v2.7.2 — 服务器（Hub）配置（DMP 面板集成渲染，强制模板）\n")
	b.WriteString("# 本文件由 DMP 启动时从设置渲染生成，不要手工编辑：改设置请在管理面板里改。\n")
	b.WriteString("# 拓扑：仅 client -> server，不能 client -> client，不做任何转发。\n")
	b.WriteString("# 强制项：no_tun=true、回环 RPC 管理口、Forward 链无放行规则，\n")
	b.WriteString("# 管理口只对第一个注册的设备（管理员设备）放行，禁用设备被整机 DROP。\n")
	b.WriteString("hostname = \"easytier-server\"\n")
	b.WriteString("instance_name = \"easytier-server\"\n")
	fmt.Fprintf(&b, "ipv4 = %s\n", strconv.Quote(c.VirtualIP))
	fmt.Fprintf(&b, "listeners = [\"udp://0.0.0.0:%d\"]\n", c.ListenPort)
	fmt.Fprintf(&b, "udp_whitelist = [%s]\n", tomlPorts(udpPorts))
	b.WriteString("\n[network_identity]\n")
	fmt.Fprintf(&b, "network_name = %s\n", strconv.Quote(c.NetworkName))
	fmt.Fprintf(&b, "network_secret = %s\n", strconv.Quote(c.NetworkSecret))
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

	b.WriteString(aclSection(c, subnet, tcpPorts, udpPorts, server32, admin))
	return b.String(), nil
}

// RenderACL 返回可直接喂 easytier-cli acl set 的 ACL 段（与 acl-apply.sh 的提取结果一致）。
func RenderACL(c Config) (string, error) {
	full, err := RenderConfig(c)
	if err != nil {
		return "", err
	}
	idx := strings.Index(full, "[[acl.acl_v1.chains]]")
	if idx < 0 {
		return "", fmt.Errorf("渲染结果缺少 ACL 段")
	}
	return full[idx:], nil
}

func aclSection(c Config, subnet string, tcpPorts, udpPorts []string, server32 string, admin *Device) string {
	var b strings.Builder
	disabled := []Device{}
	for _, d := range c.Devices {
		if !d.Enabled {
			disabled = append(disabled, d)
		}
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

	// 管理员设备 -> 管理口（TCP，仅此一台设备）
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

	fmt.Fprintf(&b, `
[[acl.acl_v1.chains.rules]]
name = "allow-client-to-server-tcp"
priority = 1000
enabled = %t
protocol = 1
ports = [%s]
source_ips = [%s]
destination_ips = [%s]
action = 1
stateful = true

[[acl.acl_v1.chains.rules]]
name = "allow-client-to-server-udp"
priority = 999
enabled = %t
protocol = 2
ports = [%s]
source_ips = [%s]
destination_ips = [%s]
action = 1
stateful = true

[[acl.acl_v1.chains.rules]]
name = "allow-client-ping-server"
priority = 998
enabled = true
protocol = 3
source_ips = [%s]
destination_ips = [%s]
action = 1
`, len(tcpPorts) > 0, tomlPorts(tcpPorts), strconv.Quote(subnet), strconv.Quote(server32),
		len(udpPorts) > 0, tomlPorts(udpPorts), strconv.Quote(subnet), strconv.Quote(server32),
		strconv.Quote(subnet), strconv.Quote(server32))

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
	fmt.Fprintf(&b, `
[[acl.acl_v1.chains.rules]]
name = "allow-server-tcp-reply"
priority = 1001
enabled = %t
protocol = 1
source_ips = [%s]
destination_ips = [%s]
action = 1

[[acl.acl_v1.chains.rules]]
name = "allow-server-udp-reply"
priority = 1000
enabled = %t
protocol = 2
source_ips = [%s]
destination_ips = [%s]
action = 1

[[acl.acl_v1.chains.rules]]
name = "allow-server-ping-reply"
priority = 1000
enabled = true
protocol = 3
source_ips = [%s]
destination_ips = [%s]
action = 1
`, len(tcpPorts) > 0, replySrc, strconv.Quote(subnet),
		len(udpPorts) > 0, replySrc, strconv.Quote(subnet),
		replySrc, strconv.Quote(subnet))

	// ---- Forward：永远默认 DROP 且无任何规则 ----
	b.WriteString(`
# Forward 默认 DROP 且无任何放行规则：客户端<->客户端经服务器中转必被拦。
[[acl.acl_v1.chains]]
name = "forward"
chain_type = 3
enabled = true
default_action = 2
`)
	return b.String()
}

func sanitizeRuleName(s string) string {
	r := strings.NewReplacer(".", "-", "/", "-")
	return r.Replace(s)
}
