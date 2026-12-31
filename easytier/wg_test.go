package easytier

import (
	"bytes"
	"encoding/hex"
	"strings"
	"testing"
)

func TestHKDFSHA256RFC5869(t *testing.T) {
	// RFC 5869 Test Case 1 (SHA-256)
	ikm := bytes.Repeat([]byte{0x0b}, 22)
	salt, _ := hex.DecodeString("000102030405060708090a0b0c")
	info, _ := hex.DecodeString("f0f1f2f3f4f5f6f7f8f9")
	want, _ := hex.DecodeString("3cb25f25faacd57a90434f64d0362f2a" +
		"2d2d0a90cf1a5a4c5db02d56ecc4c5bf34007208d5b887185865")
	got := hkdfSHA256(ikm, salt, info, 42)
	if !bytes.Equal(got, want) {
		t.Fatalf("HKDF mismatch:\ngot  %x\nwant %x", got, want)
	}
}

func TestWgClientNameAndDerivation(t *testing.T) {
	if got := WgClientName(Device{ID: 7, Name: "张三"}); got != "dmp-7" {
		t.Fatalf("ID name = %q, want dmp-7", got)
	}
	if got := WgClientName(Device{Name: "Alice PC"}); got != "alice-pc" {
		t.Fatalf("sanitized name = %q, want alice-pc", got)
	}
	// 32-byte zero private key is a valid X25519 input for derivation purposes
	serverPriv := "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="
	a, err := WgClientPrivateKeyB64(serverPriv, "dmp-7")
	if err != nil {
		t.Fatal(err)
	}
	b, err := WgClientPrivateKeyB64(serverPriv, "dmp-7")
	if err != nil {
		t.Fatal(err)
	}
	if a != b || len(a) == 0 {
		t.Fatalf("derivation not deterministic: %q vs %q", a, b)
	}
	pub, err := WgServerPublicKey(serverPriv)
	if err != nil || pub == "" {
		t.Fatalf("server public key: %q err=%v", pub, err)
	}
}

func TestRenderConfigWithWgPortal(t *testing.T) {
	cfg := Config{
		Settings: Settings{
			ListenPort:    11010,
			VirtualIP:     "10.144.144.1",
			NetworkName:   "easylan",
			WgEnabled:     true,
			WgPort:        0, // -> 11011
			WgPrivateKey:  "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=",
			RpcPortal:     "127.0.0.1:15888",
			UDPPorts:      []string{},
			TCPPorts:      []string{},
			AdminTCPPorts: []string{"8080"},
			AdminUDPPorts: []string{"53"},
		},
		NetworkSecret: "testsecret123",
		MgmtPort:      8080,
		Devices: []Device{
			{ID: 1, Name: "admin", VirtualIP: "10.144.144.2", IsAdmin: true, Enabled: true},
			{ID: 2, Name: "player", VirtualIP: "10.144.144.3", Group: "default", Enabled: true},
		},
		Groups: []Group{{Name: "default"}, {Name: "admin", TCPPorts: []string{"8080"}, UDPPorts: []string{"53"}}},
	}
	out, err := RenderConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"[vpn_portal_config]",
		"wireguard_listen = \"0.0.0.0:11011\"",
		"name = \"dmp-1\"",
		"groups = [\"admin\"]",
		"name = \"dmp-2\"",
		"groups = [\"default\"]",
		"[acl.acl_v1.group]",
		"declares = [",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("rendered config missing %q", want)
		}
	}
	// WG port appearing in a group UDP allowlist must be rejected at render time
	cfg.Groups[0].UDPPorts = []string{"11011"}
	if _, err := RenderConfig(cfg); err == nil {
		t.Fatal("expected render error when WG port is in group UDP ports")
	}
}

func TestRenderShareURIs(t *testing.T) {
	// easytier:// 行格式与 v2rayE 客户端 EasytierFmt 的解析约定互通（见其单测中的同形样例）
	got := RenderEasytierShareURI("testsecret123", "203.0.113.9", 11010, "easylan", "10.144.144.3/24", "player", "player@default")
	want := "easytier://testsecret123@203.0.113.9:11010?name=easylan&ip=10.144.144.3%2F24&hostname=player#player%40default"
	if got != want {
		t.Fatalf("easytier share uri:\ngot  %s\nwant %s", got, want)
	}
	// wireguard:// 行：私钥进 userinfo、服务端公钥/接口地址进 query，v2rayN WireguardFmt 可解
	gotWg := RenderWgShareURI("AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=", "L+V9o0fNYkMVKNqsX7spBzD/9oSvxM/C7ZCZX1jLO3Q=", "203.0.113.9", "10.144.144.3/24", "player@default", 11011)
	wantWg := "wireguard://AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA%3D@203.0.113.9:11011?publickey=L%2BV9o0fNYkMVKNqsX7spBzD%2F9oSvxM%2FC7ZCZX1jLO3Q%3D&address=10.144.144.3%2F24#player%40default"
	if gotWg != wantWg {
		t.Fatalf("wireguard share uri:\ngot  %s\nwant %s", gotWg, wantWg)
	}
}

func TestRenderConfigWithoutWgPortal(t *testing.T) {
	cfg := Config{
		Settings:      Settings{ListenPort: 11010, VirtualIP: "10.144.144.1", NetworkName: "easylan", RpcPortal: "127.0.0.1:15888"},
		NetworkSecret: "testsecret123",
	}
	out, err := RenderConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "vpn_portal") || strings.Contains(out, "acl_v1.group") {
		t.Fatal("portal/group declarations must not render when WG is disabled")
	}
}
