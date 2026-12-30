package easytier

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"dst-management-platform-api/constant"
	"dst-management-platform-api/easytier"
	"dst-management-platform-api/logger"
	"dst-management-platform-api/service"

	"gorm.io/gorm"
)

// 订阅链接：每台设备一个独立令牌，凭令牌即可经 GET /v3/easytier/subscribe/<token>
// 拉取本设备的 client.toml（免面板登录，token 即凭证，等同 VPN 订阅链接）。
// 令牌可轮换、设备禁用即失效；令牌不经设备列表接口外泄（模型 json:"-"）。

// SubscribeRequest 订阅链接生成入参（管理员专用）
type SubscribeRequest struct {
	DeviceID int  `json:"deviceId"`
	Reset    bool `json:"reset"` // true 时轮换出新令牌（旧链接立即失效）
}

// SubscribeLinkData 返回给面板前端的订阅信息（前端拼当前面板 origin 成完整链接）
type SubscribeLinkData struct {
	DeviceID   int    `json:"deviceId"`
	Token      string `json:"token"`
	Path       string `json:"path"`       // /v3/easytier/subscribe/<token>
	ListenPort int    `json:"listenPort"` // 同端口订阅服务的 TCP 端口（>0 时链接拼 http://主机:该端口/path），0 表示走面板主端口
}

// SubscribeLink 生成（或轮换）设备订阅令牌并返回订阅路径
func (s *Service) SubscribeLink(req SubscribeRequest) service.Result {
	device, err := s.deviceDao.GetByID(req.DeviceID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return service.Fail(constant.CodeEasytierDeviceNotFound)
		}
		logger.Logger.Errorf("读取接入设备失败, err: %v", err)
		return service.Fail(constant.CodeEasytierDBError)
	}
	token := device.SubscribeToken
	if token == "" || req.Reset {
		token, err = s.newSubscribeToken()
		if err != nil {
			logger.Logger.Errorf("生成订阅令牌失败, err: %v", err)
			return service.Fail(constant.CodeEasytierDBError)
		}
		if err := s.deviceDao.SetSubscribeToken(device.ID, token); err != nil {
			logger.Logger.Errorf("保存订阅令牌失败, err: %v", err)
			return service.Fail(constant.CodeEasytierDBError)
		}
	}
	return service.Msg("easytier subscribe link", SubscribeLinkData{
		DeviceID:   device.ID,
		Token:      token,
		Path:       "/v3/easytier/subscribe/" + token,
		ListenPort: s.SubscribePort(),
	})
}

// newSubscribeToken 生成 32 字节随机令牌（64 位十六进制）并查重
func (s *Service) newSubscribeToken() (string, error) {
	for range 5 {
		raw := make([]byte, 32)
		if _, err := rand.Read(raw); err != nil {
			return "", err
		}
		token := hex.EncodeToString(raw)
		if _, err := s.deviceDao.GetBySubscribeToken(token); errors.Is(err, gorm.ErrRecordNotFound) {
			return token, nil
		} else if err != nil {
			return "", err
		}
	}
	return "", fmt.Errorf("连续多次生成重复订阅令牌")
}

// SubscribeConfig 按令牌下发设备 client.toml（公开接口，无登录）：
// peerHost 为玩家拨入 Hub 的主机（调用方以 ?peer= 或请求 Host 传入）。
// 返回的第二个值是 HTTP 状态：404 令牌不存在、403 设备已禁用、500 服务端问题。
func (s *Service) SubscribeConfig(token, peerHost string) (string, int) {
	device, err := s.deviceDao.GetBySubscribeToken(token)
	if err != nil {
		return "", 404
	}
	if !device.Enabled {
		return "", 403
	}
	setting, _, ok := s.loadSetting()
	if !ok {
		return "", 500
	}
	secret, err := s.mgr.EnsureSecret()
	if err != nil {
		logger.Logger.Errorf("订阅下发读取网络密钥失败, err: %v", err)
		return "", 500
	}
	subnet, err := easytier.SubnetOf(setting.VirtualIP)
	if err != nil {
		return "", 500
	}
	prefix := subnet[strings.LastIndex(subnet, "/")+1:]
	peerURI := fmt.Sprintf("udp://%s:%d", peerHost, setting.ListenPort)
	return easytier.RenderClientToml(device.Name, device.VirtualIP+"/"+prefix, setting.NetworkName, secret, peerURI), 200
}
