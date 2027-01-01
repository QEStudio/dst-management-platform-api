package easytier

import (
	"strings"
	"testing"
)

// 通用组（default）动态并入全部房间端口，但管理口与保护端口仍被雕刻。
func TestEffectiveDefaultGroupIncludesAllRooms(t *testing.T) {
	cfg := Config{
		Settings: Settings{ListenPort: 11010, RpcPortal: "127.0.0.1:15888"},
		MgmtPort: 8080,
		Groups: []Group{
			{Name: GroupDefault, TCPPorts: []string{"8080", "22"}},
			{Name: GroupAdmin, TCPPorts: []string{"1-65535"}},
			{Name: "room-1", RoomID: 1, UDPPorts: []string{"10999"}},
			{Name: "room-2", RoomID: 2, UDPPorts: []string{"11000", "11010"}},
			{Name: "game", RoomIDs: []int{2}},
		},
	}
	tcp, udp := cfg.EffectiveGroupPorts(GroupDefault)
	if PortContains(tcp, 8080) {
		t.Fatalf("mgmt port must be carved from default group: %v", tcp)
	}
	if !PortContains(tcp, 22) {
		t.Fatalf("default group own port 22 missing: %v", tcp)
	}
	if !PortContains(udp, 10999) || !PortContains(udp, 11000) {
		t.Fatalf("default group should include all room ports: %v", udp)
	}
	if PortContains(udp, 11010) {
		t.Fatalf("listen port must be carved from UDP: %v", udp)
	}
	// 自定义组只并入关联房间（room-2），不含 room-1
	_, udp = cfg.EffectiveGroupPorts("game")
	if PortContains(udp, 10999) {
		t.Fatalf("custom group must not include unlinked room-1: %v", udp)
	}
	if !PortContains(udp, 11000) {
		t.Fatalf("custom group should include linked room-2: %v", udp)
	}
}

// 管理员组全端口：保护端口（RPC/接入 UDP/管理口）在渲染层被雕刻。
func TestEffectiveAdminGroupCarvesProtected(t *testing.T) {
	cfg := Config{
		Settings: Settings{ListenPort: 11010, RpcPortal: "127.0.0.1:15888", WgEnabled: true, WgPort: 11011},
		MgmtPort: 8080,
		Groups: []Group{
			{Name: GroupAdmin, TCPPorts: []string{"1-65535"}, UDPPorts: []string{"1-65535"}},
		},
	}
	tcp, udp := cfg.EffectiveGroupPorts(GroupAdmin)
	for _, p := range []int{8080, 15888} {
		if PortContains(tcp, p) {
			t.Fatalf("admin TCP must carve protected %d: %v", p, tcp)
		}
	}
	for _, p := range []int{8080, 15888, 11010, 11011} {
		if PortContains(udp, p) {
			t.Fatalf("admin UDP must carve protected %d: %v", p, udp)
		}
	}
	if !PortContains(tcp, 443) || !PortContains(udp, 10999) {
		t.Fatalf("admin group should keep ordinary ports: tcp=%v udp=%v", tcp, udp)
	}
}

// 校验：非管理员组含 RPC 硬禁；管理员组全端口放行（渲染雕刻）。
func TestValidateGroupPortsAdminExemption(t *testing.T) {
	if err := ValidateGroupPorts("g", []string{"15888"}, nil, 11010, 15888, 0); err == nil {
		t.Fatal("non-admin group containing RPC port must be rejected")
	}
	if err := ValidateGroupPortsEx("admin", []string{"1-65535"}, []string{"1-65535"}, 11010, 15888, 0, true); err != nil {
		t.Fatalf("admin full range must pass validation: %v", err)
	}
}

// 房间端口预警：保留端口、其它房间组、组内非饥荒端口分别命中；管理员组全端口不误报。
func TestRoomPortConflict(t *testing.T) {
	groups := []Group{
		{Name: GroupAdmin, UDPPorts: []string{"1-65535"}},
		{Name: GroupProxy},
		{Name: GroupDefault, UDPPorts: []string{"53"}},
		{Name: "game", UDPPorts: []string{"7777"}},
		{Name: "room-3", RoomID: 3, UDPPorts: []string{"10999"}},
	}
	cases := []struct {
		ports []int
		room  int
		want  int
	}{
		{[]int{11010}, 0, 11010}, // 接入监听
		{[]int{15888}, 0, 15888}, // RPC
		{[]int{11011}, 0, 11011}, // WG 门户
		{[]int{8080}, 0, 8080},   // 管理口
		{[]int{53}, 0, 53},       // 通用组手填非饥荒端口
		{[]int{7777}, 0, 7777},   // 自定义组非饥荒端口
		{[]int{10999}, 0, 10999}, // 其它房间组
		{[]int{10999}, 3, 0},     // 自身房间更新放行
		{[]int{12000}, 0, 0},     // 空闲端口放行（不被管理员全端口误报）
	}
	for _, tc := range cases {
		got, why := RoomPortConflict(tc.ports, 11010, 15888, 11011, 8080, groups, tc.room)
		if got != tc.want {
			t.Fatalf("ports=%v room=%d: conflict=%d (%s), want %d", tc.ports, tc.room, got, why, tc.want)
		}
	}
}

// Hub 渲染代理出口；客户端 toml 代理组开 exit node。
func TestRenderProxyExit(t *testing.T) {
	cfg := Config{
		Settings: Settings{
			ListenPort: 11010, VirtualIP: "10.144.144.1", NetworkName: "easylan",
			RpcPortal: "127.0.0.1:15888", ExitNodes: []string{"10.144.144.9"},
		},
		NetworkSecret: "testsecret123",
		Devices:       []Device{{ID: 9, Name: "exit", VirtualIP: "10.144.144.9", Group: GroupProxy, Enabled: true}},
		Groups:        []Group{{Name: GroupProxy}},
	}
	out, err := RenderConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`exit_nodes = ["10.144.144.9"]`, `socks5_proxy = "socks5://127.0.0.1:11081"`, "allow-proxy-stack-to-exit", "allow-exit-reply-to-proxy-stack"} {
		if !strings.Contains(out, want) {
			t.Fatalf("rendered config missing %q", want)
		}
	}
	plain := RenderClientToml("p", "10.144.144.3/24", "easylan", "testsecret123", "udp://h:11010")
	if strings.Contains(plain, "enable_exit_node") {
		t.Fatal("plain client toml must not enable exit node")
	}
	exit := RenderClientTomlEx("p", "10.144.144.9/24", "easylan", "testsecret123", "udp://h:11010", true)
	if !strings.Contains(exit, "enable_exit_node = true") {
		t.Fatalf("proxy client toml must enable exit node:\n%s", exit)
	}
	uri := RenderEasytierShareURIEx("s3cr3t", "h", 11010, "easylan", "10.144.144.9/24", "exit", "exit", true)
	if !strings.Contains(uri, "&exit=1") {
		t.Fatalf("proxy share URI must carry exit=1: %s", uri)
	}
}
