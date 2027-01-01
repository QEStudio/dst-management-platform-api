package easytier

import (
	"fmt"
	"strings"
	"testing"
)

// 虚拟网段前缀长度：网段推导、容量、跨八位组分配、耗尽与绕回。
func TestSubnetOfPrefixAndCapacity(t *testing.T) {
	cases := []struct {
		ip     string
		prefix int
		want   string
	}{
		{"10.144.144.1", 24, "10.144.144.0/24"},
		{"10.144.144.1", 20, "10.144.144.0/20"},
		{"10.144.144.1", 16, "10.144.0.0/16"},
		{"10.144.144.1", 0, "10.144.144.0/24"}, // 0 按默认 /24
		{"192.168.5.9", 28, "192.168.5.0/28"},
	}
	for _, tc := range cases {
		got, err := SubnetOfPrefix(tc.ip, tc.prefix)
		if err != nil || got != tc.want {
			t.Fatalf("SubnetOfPrefix(%q,%d) = %q,%v want %q", tc.ip, tc.prefix, got, err, tc.want)
		}
	}
	for _, bad := range []int{7, 31, 32} {
		if _, err := SubnetOfPrefix("10.144.144.1", bad); err == nil {
			t.Fatalf("prefix /%d should be rejected", bad)
		}
	}
	for prefix, want := range map[int]int{24: 253, 20: 4093, 16: 65533, 0: 253} {
		if got := AddressCapacity(prefix); got != want {
			t.Fatalf("AddressCapacity(%d) = %d want %d", prefix, got, want)
		}
	}
}

func TestNextFreeIPPrefixCrossOctet(t *testing.T) {
	used := map[string]bool{"10.144.144.1": true}
	// 占满 10.144.144.2 ~ .255 与 10.144.145.0（/16 内 .0 是合法主机地址）
	for h := 2; h <= 255; h++ {
		used[fmt.Sprintf("10.144.144.%d", h)] = true
	}
	used["10.144.145.0"] = true
	got, err := NextFreeIPPrefix("10.144.144.1", 16, used)
	if err != nil || got != "10.144.145.1" {
		t.Fatalf("NextFreeIPPrefix /16 = %q,%v want 10.144.145.1", got, err)
	}

	// /24 耗尽报错
	full := map[string]bool{}
	for h := 2; h <= 254; h++ {
		full[fmt.Sprintf("10.144.144.%d", h)] = true
	}
	if _, err := NextFreeIPPrefix("10.144.144.1", 24, full); err == nil {
		t.Fatal("/24 exhausted should error")
	}
}

func TestNextFreeIPPrefixWrapAround(t *testing.T) {
	// 服务器在网段末尾（.14/28）：从服务器之后无可用（.15 是广播），绕回取 .1
	got, err := NextFreeIPPrefix("10.0.0.14", 28, map[string]bool{})
	if err != nil || got != "10.0.0.1" {
		t.Fatalf("wrap = %q,%v want 10.0.0.1", got, err)
	}
	// 默认路径：服务器 .1 → 首个设备 .2
	got, err = NextFreeIP("10.144.144.1", map[string]bool{})
	if err != nil || got != "10.144.144.2" {
		t.Fatalf("NextFreeIP = %q,%v want 10.144.144.2", got, err)
	}
}

// 大网段渲染：Hub 本身只写服务器裸 IP（掩码在客户端配置里），
// ACL 按设备 /32 隔离与掩码无关；/24 之外的地址（如 10.144.145.7）合法入册。
func TestRenderWideSubnet(t *testing.T) {
	cfg := Config{
		Settings: Settings{
			ListenPort: 11010, VirtualIP: "10.144.144.1", VirtualPrefixLen: 16, NetworkName: "easylan",
			RpcPortal: "127.0.0.1:15888",
		},
		NetworkSecret: "testsecret123",
		Devices:       []Device{{ID: 2, Name: "d", VirtualIP: "10.144.145.7", Group: GroupDefault, Enabled: true}},
	}
	out, err := RenderConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "10.144.145.7/32") {
		t.Fatalf("wide-subnet device /32 rule missing:\n%s", out)
	}
	client := RenderClientTomlEx("d", "10.144.145.7/16", "easylan", "testsecret123", "udp://h:11010", false)
	if !strings.Contains(client, `ipv4 = "10.144.145.7/16"`) {
		t.Fatalf("client toml should carry /16:\n%s", client)
	}
	if err := ValidateSettings(cfg.Settings, 8080); err != nil {
		t.Fatalf("wide subnet settings should validate: %v", err)
	}
	cfg.VirtualPrefixLen = 31
	if err := ValidateSettings(cfg.Settings, 8080); err == nil {
		t.Fatal("/31 should fail validation")
	}
}
