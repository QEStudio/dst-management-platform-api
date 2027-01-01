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
	host := peerHost
	if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
		host = "[" + host + "]" // IPv6 字面量进 URI 需中括号（与 PeerHostFrom 的输出约定一致）
	}
	extra := ""
	if exitNode {
		extra = "&exit=1"
	}
	return fmt.Sprintf("easytier://%s@%s:%d?name=%s&ip=%s&hostname=%s%s#%s",
		pctEncodeAll(networkSecret), host, listenPort,
		pctEncodeAll(networkName), pctEncodeAll(ipv4WithPrefix), pctEncodeAll(hostname), extra, pctEncodeAll(remark))
}
