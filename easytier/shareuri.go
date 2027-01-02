package easytier

import (
	"fmt"
	"strings"
)

// RenderEasytierShareURI 渲染一行 easytier:// 分享 URI（本组 "v2rayE" EasyTier-only
// 客户端的订阅行单位）：
// easytier://<网络密钥>@<接入主机>:<接入端口>?name=<网络名>&ip=<虚拟IP/前缀>&hostname=<设备名>#<备注>
// 客户端导入后按此参数生成 easytier-core 客户端 toml（TUN 模式 no_tun=false），
// 与直接下发 client.toml 等价，只是把多行配置压成订阅可批量分发的一行。
func RenderEasytierShareURI(networkSecret, peerHost string, listenPort int, networkName, ipv4WithPrefix, hostname, remark string) string {
	return RenderEasytierShareURIEx(networkSecret, peerHost, listenPort, networkName, ipv4WithPrefix, hostname, remark, false)
}

// RenderEasytierShareURIEx 同 RenderEasytierShareURI；exitNode=true（代理组设备）时
// 追加 &exit=1，客户端据此生成 enable_exit_node=true 的客户端配置。
func RenderEasytierShareURIEx(networkSecret, peerHost string, listenPort int, networkName, ipv4WithPrefix, hostname, remark string, exitNode bool) string {
	return RenderEasytierShareURIEx2(networkSecret, peerHost, listenPort, networkName, ipv4WithPrefix, hostname, remark, exitNode, "", "", "")
}

// RenderEasytierShareURIEx2 同 RenderEasytierShareURIEx；hubIP/tcpPorts/udpPorts 非空时
// 追加 &hub=<Hub 虚拟IP>&tcp=<端口列表>&udp=<端口列表>，仅供客户端编辑窗只读展示
// 「服务器支持访问哪些端口」，不影响客户端配置生成。
func RenderEasytierShareURIEx2(networkSecret, peerHost string, listenPort int, networkName, ipv4WithPrefix, hostname, remark string, exitNode bool, hubIP, tcpPorts, udpPorts string) string {
	host := peerHost
	if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
		host = "[" + host + "]" // IPv6 字面量进 URI 需中括号（与 PeerHostFrom 的输出约定一致）
	}
	extra := ""
	if exitNode {
		extra += "&exit=1"
	}
	if hubIP != "" {
		extra += "&hub=" + pctEncodeAll(hubIP)
	}
	if tcpPorts != "" {
		extra += "&tcp=" + pctEncodeAll(tcpPorts)
	}
	if udpPorts != "" {
		extra += "&udp=" + pctEncodeAll(udpPorts)
	}
	return fmt.Sprintf("easytier://%s@%s:%d?name=%s&ip=%s&hostname=%s%s#%s",
		pctEncodeAll(networkSecret), host, listenPort,
		pctEncodeAll(networkName), pctEncodeAll(ipv4WithPrefix), pctEncodeAll(hostname), extra, pctEncodeAll(remark))
}
