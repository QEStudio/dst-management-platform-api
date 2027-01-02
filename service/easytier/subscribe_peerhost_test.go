package easytier

import "testing"

// PeerHostFrom 拨入主机解析优先级：?peer= > 设置的公网地址 > 请求 Host。
func TestPeerHostFromPriority(t *testing.T) {
	cases := []struct {
		name      string
		queryPeer string
		reqHost   string
		setting   string
		want      string
	}{
		{"query wins over setting and host", "203.0.113.9", "panel.example.com:36752", "198.51.100.7", "203.0.113.9"},
		{"setting wins over forwarded host", "", "127.0.0.1:36752", "198.51.100.7", "198.51.100.7"},
		{"setting port stripped", "", "10.0.0.2:8080", "198.51.100.7:36752", "198.51.100.7"},
		{"setting domain", "", "127.0.0.1:36752", "et.example.com", "et.example.com"},
		{"fallback to request host strip port", "", "panel.example.com:36752", "", "panel.example.com"},
		{"ipv6 setting with port bracketed", "", "", "[2400:cb00::1]:36752", "[2400:cb00::1]"},
		{"ipv6 bare setting bracketed", "", "", "2400:cb00::1", "[2400:cb00::1]"},
		{"all empty", "", "", "", ""},
	}
	for _, tc := range cases {
		if got := PeerHostFrom(tc.queryPeer, tc.reqHost, tc.setting); got != tc.want {
			t.Errorf("%s: PeerHostFrom(%q, %q, %q) = %q, want %q", tc.name, tc.queryPeer, tc.reqHost, tc.setting, got, tc.want)
		}
	}
}

// pickPeerHost 自动识别兜底：请求 Host 是回环/私有地址时改用识别到的公网出口 IP；
// 面板本来用公网地址打开时 Host 优先，不查外网识别结果。
func TestPickPeerHostAutoDetect(t *testing.T) {
	cases := []struct {
		name      string
		queryPeer string
		reqHost   string
		setting   string
		detected  string
		want      string
	}{
		{"loopback host falls to detected", "", "127.0.0.1:36752", "", "203.0.113.9", "203.0.113.9"},
		{"private host falls to detected", "", "172.18.0.61:36752", "", "203.0.113.9", "203.0.113.9"},
		{"localhost falls to detected", "", "localhost:36752", "", "203.0.113.9", "203.0.113.9"},
		{"public domain host beats detected", "", "panel.example.com:36752", "", "203.0.113.9", "panel.example.com"},
		{"public ip host beats detected", "", "198.51.100.2:36752", "", "203.0.113.9", "198.51.100.2"},
		{"setting beats detected", "", "127.0.0.1:36752", "198.51.100.7", "203.0.113.9", "198.51.100.7"},
		{"query beats detected", "10.0.0.9", "127.0.0.1:36752", "", "203.0.113.9", "10.0.0.9"},
		{"no detected falls back to loopback host", "", "127.0.0.1:36752", "", "", "127.0.0.1"},
	}
	for _, tc := range cases {
		if got := pickPeerHost(tc.queryPeer, tc.reqHost, tc.setting, tc.detected); got != tc.want {
			t.Errorf("%s: pickPeerHost(%q, %q, %q, %q) = %q, want %q", tc.name, tc.queryPeer, tc.reqHost, tc.setting, tc.detected, got, tc.want)
		}
	}
}
