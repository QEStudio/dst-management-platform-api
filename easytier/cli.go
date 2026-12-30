package easytier

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
)

// Peer 是 easytier-cli -o json peer list 的一条输出（字段按官方输出实测）。
type Peer struct {
	CIDR        string `json:"cidr"`
	IPv4        string `json:"ipv4"`
	Hostname    string `json:"hostname"`
	Cost        string `json:"cost"`
	LatMs       string `json:"lat_ms"`
	LossRate    string `json:"loss_rate"`
	RxBytes     string `json:"rx_bytes"`
	TxBytes     string `json:"tx_bytes"`
	TunnelProto string `json:"tunnel_proto"`
	NatType     string `json:"nat_type"`
	ID          string `json:"id"`
	Version     string `json:"version"`
}

// Cli 是 easytier-cli 的薄封装：全部走 argv 形式（不拼 shell），
// RPC 只连本机回环管理口。
type Cli struct {
	Path   string
	Portal string
}

func NewCli(path, portal string) *Cli {
	if portal == "" {
		portal = DefaultRPCPortal
	}
	return &Cli{Path: path, Portal: portal}
}

func (c *Cli) run(args ...string) (string, error) {
	full := []string{"-p", c.Portal, "-o", "json"}
	full = append(full, args...)
	cmd := exec.Command(c.Path, full...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(stdout.String())
		}
		return "", fmt.Errorf("%w: easytier-cli %s 失败: %s", err, strings.Join(args, " "), msg)
	}
	return stdout.String(), nil
}

// Peers 列出当前已接入的对等节点（含服务器自身一条，ipv4 为服务器虚拟 IP）。
func (c *Cli) Peers() ([]Peer, error) {
	out, err := c.run("peer", "list")
	if err != nil {
		return nil, err
	}
	var peers []Peer
	if err := json.Unmarshal([]byte(out), &peers); err != nil {
		return nil, fmt.Errorf("解析 easytier-cli peer list 输出失败: %w", err)
	}
	return peers, nil
}

// ApplyACL 全量替换运行时 ACL 并同步 UDP 白名单（acl set 不更新 whitelist，
// 无 TUN 用户态代理按白名单转发 UDP，见 server/acl-apply.sh 的实测结论）。
func (c *Cli) ApplyACL(aclFile string, udpPorts []string) error {
	if _, err := c.run("acl", "set", "@"+aclFile); err != nil {
		return err
	}
	if len(udpPorts) > 0 {
		if _, err := c.run("whitelist", "set-udp", PortsString(udpPorts)); err != nil {
			return err
		}
	}
	return nil
}

// ACLStats 返回 acl stats 的原始 JSON（结构含规则与命中统计，面板直接透传展示）。
func (c *Cli) ACLStats() (json.RawMessage, error) {
	out, err := c.run("acl", "stats")
	if err != nil {
		return nil, err
	}
	var raw json.RawMessage = []byte(out)
	// 校验是合法 JSON，避免把错误文本当数据返回
	var probe any
	if err := json.Unmarshal(raw, &probe); err != nil {
		return nil, fmt.Errorf("解析 acl stats 输出失败: %w", err)
	}
	return raw, nil
}
