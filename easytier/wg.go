package easytier

import (
	"crypto/ecdh"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"net"
	"strconv"
	"strings"
)

// WireGuard 门户（可选接入方式）：easytier-core 的 --vpn-portal 能力让标准
// WireGuard 客户端以具名 attached peer 身份入网，与 easytier 客户端在同一
// Hub、同一批网络组/ACL 之下，只是入网协议不同（标准 WG 握手而非 EasyTier
// 自有协议）。门户是独立的 UDP 监听，不能与隧道监听同号（实测同号启动报
// Address in use）。本文件实现：
//   - 门户端口求值（0 = 接入端口+1）；
//   - 每客户端密钥派生：复刻 easytier-core 的 derive_named_key（HKDF-SHA256，
//     salt="easytier/wireguard-portal/v1"，info=label(domain)||label(name)，
//     domain="wireguard-client"），使面板下发的 .conf 私钥与核心在握手时
//     按名派生出的客户端公钥严格配对；
//   - 网络组声明密钥派生（由网络密钥确定性派生，不落库）；
//   - 标准 WireGuard 客户端配置渲染。

const wgPortalHKDFSalt = "easytier/wireguard-portal/v1"
const wgClientDomain = "wireguard-client"

// EffectiveWgPort 返回门户实际监听的 UDP 端口：未启用返回 0；
// WgPort>0 用存的值，否则为 ListenPort+1（相邻号，仍是两个独立监听）。
func (s Settings) EffectiveWgPort() int {
	if !s.WgEnabled {
		return 0
	}
	if s.WgPort > 0 {
		return s.WgPort
	}
	return s.ListenPort + 1
}

// WgClientName 返回一台设备在门户里的具名客户端名：优先登记 ID
// （dmp-<id>，稳定唯一，与设备改名无关），无 ID 时按设备名清洗兜底。
func WgClientName(d Device) string {
	if d.ID > 0 {
		return fmt.Sprintf("dmp-%d", d.ID)
	}
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(d.Name)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	name := strings.Trim(b.String(), "-_")
	if name == "" {
		return "dmp-device"
	}
	if len(name) > 63 {
		name = name[:63]
	}
	return name
}

// hkdfSHA256 是 RFC 5869 HKDF（salt 为 nil 时以 HashLen 全零填充），仅实现
// 本包需要的 Extract+Expand，避免为派生密钥新引第三方依赖。
func hkdfSHA256(secret, salt, info []byte, length int) []byte {
	if salt == nil {
		salt = make([]byte, sha256.Size)
	}
	mac := hmac.New(sha256.New, salt)
	mac.Write(secret)
	prk := mac.Sum(nil)

	out := []byte{}
	var prev []byte
	for counter := byte(1); len(out) < length; counter++ {
		mac = hmac.New(sha256.New, prk)
		mac.Write(prev)
		mac.Write(info)
		mac.Write([]byte{counter})
		prev = mac.Sum(nil)
		out = append(out, prev...)
	}
	return out[:length]
}

// deriveNamedKey 复刻 easytier-core 的 derive_named_key 实现。
func deriveNamedKey(master []byte, domain, name string) []byte {
	label := func(s string) []byte {
		var lenBuf [4]byte
		binary.BigEndian.PutUint32(lenBuf[:], uint32(len(s)))
		return append(lenBuf[:], s...)
	}
	info := append(label(domain), label(name)...)
	return hkdfSHA256(master, []byte(wgPortalHKDFSalt), info, 32)
}

func decodeWgKey(b64 string) ([]byte, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(b64))
	if err != nil {
		return nil, fmt.Errorf("WireGuard 私钥不是合法 base64: %w", err)
	}
	if len(raw) != 32 {
		return nil, fmt.Errorf("WireGuard 私钥长度不合法（须为 32 字节）")
	}
	return raw, nil
}

// ValidateWgKey 校验一串 base64 是否是合法的 32 字节 WireGuard 私钥（供渲染层挡错误配置）。
func ValidateWgKey(b64 string) error {
	_, err := decodeWgKey(b64)
	return err
}

// WgServerPublicKey 由服务端私钥（base64）算出公钥（base64），供下发给客户端的 .conf。
func WgServerPublicKey(b64 string) (string, error) {
	raw, err := decodeWgKey(b64)
	if err != nil {
		return "", err
	}
	key, err := ecdh.X25519().NewPrivateKey(raw)
	if err != nil {
		return "", fmt.Errorf("解析 WireGuard 服务端私钥失败: %w", err)
	}
	return base64.StdEncoding.EncodeToString(key.PublicKey().Bytes()), nil
}

// WgClientPrivateKeyB64 按 easytier-core 的派生规则算出具名客户端的私钥（base64），
// 与核心握手时按同一规则派生的公钥配对。
func WgClientPrivateKeyB64(serverPrivB64, clientName string) (string, error) {
	raw, err := decodeWgKey(serverPrivB64)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(deriveNamedKey(raw, wgClientDomain, clientName)), nil
}

// WgGroupSecret 由网络密钥派生某个 ACL 网络组的声明密钥（确定性派生，不落库）。
// 声明密钥只用于在核心里登记组名；WG 客户端的组归属由服务端配置绑定，
// 客户端不接触该密钥。
func WgGroupSecret(networkSecret, group string) string {
	sum := sha256.Sum256([]byte(networkSecret + "|easytier-wg-group|" + group))
	return hex.EncodeToString(sum[:])
}

// ValidateWgSettings 校验门户相关设置（未启用直接通过）。effectivePort 为求值后的监听端口。
func ValidateWgSettings(s Settings) error {
	if !s.WgEnabled {
		return nil
	}
	port := s.EffectiveWgPort()
	if port < 1 || port > 65535 {
		return fmt.Errorf("WireGuard 门户端口 %d 不合法（接入端口为 %d 时门户端口会溢出，请显式指定 wgPort）", port, s.ListenPort)
	}
	if port == s.ListenPort {
		return fmt.Errorf("WireGuard 门户端口 %d 与 EasyTier 接入端口不能相同（两种协议的 UDP 监听不能共用一个号码）", port)
	}
	if err := ValidateWgKey(s.WgPrivateKey); err != nil {
		return fmt.Errorf("门户服务端私钥未就绪: %w", err)
	}
	return nil
}

// RenderWgClientConfig 渲染一台设备的标准 WireGuard 客户端配置（.conf）：
// 玩家用自备的 WireGuard 客户端（官方或系统实现）导入即可入网。
// AllowedIPs 只放服务器虚拟 IP/32：流量不外走互联网，不做代理出口。
func RenderWgClientConfig(deviceName, clientName, ipv4WithPrefix, serverPrivB64, serverVirtualIP, peerHost string, wgPort int) (string, error) {
	priv, err := WgClientPrivateKeyB64(serverPrivB64, clientName)
	if err != nil {
		return "", err
	}
	pub, err := WgServerPublicKey(serverPrivB64)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# DMP 面板生成：标准 WireGuard 客户端导入本文件即可入网（%s）\n", deviceName)
	b.WriteString("[Interface]\n")
	fmt.Fprintf(&b, "Address = %s\n", ipv4WithPrefix)
	fmt.Fprintf(&b, "PrivateKey = %s\n", priv)
	b.WriteString("\n[Peer]\n")
	fmt.Fprintf(&b, "PublicKey = %s\n", pub)
	fmt.Fprintf(&b, "Endpoint = %s:%d\n", peerHost, wgPort)
	fmt.Fprintf(&b, "AllowedIPs = %s/32\n", serverVirtualIP)
	b.WriteString("PersistentKeepalive = 25\n")
	return b.String(), nil
}

// pctEncodeAll 把字符串按 RFC 3986 非保留字符集逐字节百分号编码（私钥/公钥含 +/=，
// 进 URI userinfo/query 前必须全转义；v2rayN 的 WireguardFmt 解析时统一解码）。
func pctEncodeAll(s string) string {
	const hexDigits = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-', c == '.', c == '_', c == '~':
			b.WriteByte(c)
		default:
			b.WriteByte('%')
			b.WriteByte(hexDigits[c>>4])
			b.WriteByte(hexDigits[c&0x0f])
		}
	}
	return b.String()
}

// RenderWgShareURI 渲染一行 v2rayN 风格的 WireGuard 分享 URI（订阅内容的基本单位）：
// wireguard://<客户端私钥>@<接入主机>:<门户端口>?publickey=<服务端公钥>&address=<接口地址>#<备注>
// 与 v2rayE/v2rayN 的 WireguardFmt.Resolve/ToUri 互通（私钥放 userinfo、公钥与
// 接口地址走 query）。peerHost 为裸主机名或已中括号化的 IPv6 字面量。
func RenderWgShareURI(clientPrivB64, serverPubB64, peerHost, ifaceAddr, remark string, wgPort int) string {
	host := peerHost
	if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
		host = "[" + host + "]" // IPv6 字面量进 URI 需中括号（与 PeerHostFrom 的输出约定一致）
	}
	return fmt.Sprintf("wireguard://%s@%s:%d?publickey=%s&address=%s#%s",
		pctEncodeAll(clientPrivB64), host, wgPort,
		pctEncodeAll(serverPubB64), pctEncodeAll(ifaceAddr), pctEncodeAll(remark))
}

// wgPortalSection 渲染 [vpn_portal_config] 段（含具名客户端列表）。
// 未启用门户返回空串。启用时顺带校验：监听端口、每位启用设备的客户端名/IP 唯一且合法、
// 每个设备组已在 ACL 声明（声明在 aclSection 里统一输出）。
func wgPortalSection(c Config) (string, error) {
	if !c.WgEnabled {
		return "", nil
	}
	if err := ValidateWgSettings(c.Settings); err != nil {
		return "", err
	}
	subnet, err := SubnetOfPrefix(c.VirtualIP, c.PrefixLen())
	if err != nil {
		return "", err
	}
	prefix := subnet[strings.LastIndex(subnet, "/")+1:]
	declared := map[string]bool{}
	for _, g := range c.OrderedGroups() {
		declared[g.Name] = true
	}
	serverIP := net.ParseIP(c.VirtualIP).To4()
	seenNames := map[string]bool{}
	seenIPs := map[string]bool{}
	clients := []Device{}
	for _, d := range c.Devices {
		if !d.Enabled {
			continue
		}
		name := WgClientName(d)
		if seenNames[name] {
			return "", fmt.Errorf("WireGuard 门户客户端名冲突: %s", name)
		}
		seenNames[name] = true
		ip := net.ParseIP(d.VirtualIP)
		if ip == nil || ip.To4() == nil {
			return "", fmt.Errorf("设备 %s 的虚拟 IP %q 不合法", d.Name, d.VirtualIP)
		}
		if ip.To4().Equal(serverIP) {
			return "", fmt.Errorf("设备 %s 的虚拟 IP 与服务器虚拟 IP 相同，无法作为门户客户端", d.Name)
		}
		if seenIPs[d.VirtualIP] {
			return "", fmt.Errorf("WireGuard 门户客户端虚拟 IP 冲突: %s", d.VirtualIP)
		}
		seenIPs[d.VirtualIP] = true
		group := EffectiveGroupOf(d)
		if !declared[group] {
			return "", fmt.Errorf("设备 %s 所属网络组 %s 未声明（门户客户端无法归组）", d.Name, group)
		}
		clients = append(clients, d)
	}
	var b strings.Builder
	b.WriteString("\n# ---- WireGuard 门户（可选）----\n")
	b.WriteString("# 标准 WG 客户端以具名 attached peer 入网，受同一套组别 ACL 约束；不提供互联网出口。\n")
	b.WriteString("[vpn_portal_config]\n")
	fmt.Fprintf(&b, "wireguard_listen = %s\n", strconv.Quote("0.0.0.0:"+strconv.Itoa(c.EffectiveWgPort())))
	fmt.Fprintf(&b, "wireguard_private_key = %s\n", strconv.Quote(strings.TrimSpace(c.WgPrivateKey)))
	for _, d := range clients {
		fmt.Fprintf(&b, "\n[[vpn_portal_config.clients]]\nname = %s\nvirtual_ip = %s\ngroups = [%s]\n",
			strconv.Quote(WgClientName(d)),
			strconv.Quote(d.VirtualIP+"/"+prefix),
			strconv.Quote(EffectiveGroupOf(d)))
	}
	return b.String(), nil
}
