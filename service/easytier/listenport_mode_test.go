package easytier

import (
	"testing"

	"dst-management-platform-api/constant"
	"dst-management-platform-api/database/dao"
	"dst-management-platform-api/database/models"
	"dst-management-platform-api/logger"
	"dst-management-platform-api/service"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

// 接入端口模式：env=自动跟随 SERVER_PORT 环境变量（覆盖保存值），manual=手动指定（面板保存为准）。
func TestListenPortModeResolve(t *testing.T) {
	t.Setenv("SERVER_PORT", "36752")
	envSetting := &models.EasytierSetting{ListenPort: 11010, ListenPortMode: models.EasytierListenPortEnv}
	if got := resolveListenPort(envSetting); got != 36752 {
		t.Fatalf("env mode resolve = %d, want 36752", got)
	}
	applied := applyListenPortMode(envSetting)
	if applied.ListenPort != 36752 || envSetting.ListenPort != 11010 {
		t.Fatalf("apply must copy: applied=%d original=%d", applied.ListenPort, envSetting.ListenPort)
	}
	manual := &models.EasytierSetting{ListenPort: 11010, ListenPortMode: models.EasytierListenPortManual}
	if got := resolveListenPort(manual); got != 11010 {
		t.Fatalf("manual mode must ignore env, got %d", got)
	}
	legacy := &models.EasytierSetting{ListenPort: 11010} // 老库空模式按 manual
	if got := resolveListenPort(legacy); got != 11010 {
		t.Fatalf("legacy empty mode resolve = %d, want 11010", got)
	}
	t.Setenv("SERVER_PORT", "not-a-port")
	if got := resolveListenPort(envSetting); got != 11010 {
		t.Fatalf("env mode with invalid env must fall back to saved, got %d", got)
	}
}

func TestListenPortModeSettingsUpdate(t *testing.T) {
	logger.InitLogger("error")
	t.Setenv("SERVER_PORT", "36752")
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&models.EasytierSetting{}, &models.EasytierDevice{}, &models.EasytierGroup{}, &models.EasytierRevokedIP{}); err != nil {
		t.Fatal(err)
	}
	setting := models.EasytierSetting{
		Enabled: true, ListenPort: 11010, ListenPortMode: models.EasytierListenPortManual,
		VirtualIP: "10.144.144.1", NetworkName: "easylan", RpcPortal: "127.0.0.1:15888",
		AdminTCPPorts: "1-65535", AdminUDPPorts: "1-65535",
	}
	if err := db.Create(&setting).Error; err != nil {
		t.Fatal(err)
	}
	svc := New(dao.NewEasytierSettingDAO(db), dao.NewEasytierDeviceDAO(db), dao.NewEasytierGroupDAO(db), nil, nil, t.TempDir(), "", "", 8080)
	actor := service.Actor{Username: "port-test", Path: "test/port"}

	base := SettingsRequest{
		Enabled: true, ListenPort: 11010, ListenPortMode: models.EasytierListenPortEnv,
		VirtualIP: "10.144.144.1", NetworkName: "easylan", RpcPortal: "127.0.0.1:15888",
	}
	res := svc.SettingsUpdate(actor, base)
	if res.Code != 200 {
		t.Fatalf("switch to env failed: %d %v", res.Code, res.MsgArgs)
	}
	view := res.Data.(SettingsView)
	if view.ListenPort != 36752 || view.ListenPortMode != models.EasytierListenPortEnv || view.ServerPortEnv != 36752 {
		t.Fatalf("env mode view = port %d mode %q env %d", view.ListenPort, view.ListenPortMode, view.ServerPortEnv)
	}

	// 自动模式下再提交别的端口也会被环境拉回
	base.ListenPort = 9999
	res = svc.SettingsUpdate(actor, base)
	if res.Code != 200 || res.Data.(SettingsView).ListenPort != 36752 {
		t.Fatalf("env mode must override submitted port: %d %+v", res.Code, res.MsgArgs)
	}

	// 切回手动以提交值为准
	base.ListenPort = 12000
	base.ListenPortMode = models.EasytierListenPortManual
	res = svc.SettingsUpdate(actor, base)
	if res.Code != 200 {
		t.Fatalf("switch to manual failed: %d %v", res.Code, res.MsgArgs)
	}
	view = res.Data.(SettingsView)
	if view.ListenPort != 12000 || view.ListenPortMode != models.EasytierListenPortManual {
		t.Fatalf("manual view = port %d mode %q", view.ListenPort, view.ListenPortMode)
	}

	// 非法模式拒绝
	base.ListenPortMode = "bogus"
	if res := svc.SettingsUpdate(actor, base); res.Code != constant.CodeEasytierBadRequest {
		t.Fatalf("bogus mode should be BadRequest, got %d", res.Code)
	}
}
