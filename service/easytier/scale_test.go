package easytier

import (
	"encoding/base64"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"dst-management-platform-api/database/dao"
	"dst-management-platform-api/database/models"
	et "dst-management-platform-api/easytier"
	"dst-management-platform-api/logger"
	"dst-management-platform-api/service"
)

// TestScaleHundredsOfClients 近满网段规模（/24 共 253 个地址，建 250 台）的管理面操作冒烟：
// 批量登记（各自独立密钥/IP）→ 名册渲染 → 组订阅下发行数 → 禁用/轮换/删除若干台后的名册一致性。
// 核心不启动（applyAfterDeviceChange 走未运行短路），只测面板侧 DB/渲染路径的规模行为与耗时。
func TestScaleHundredsOfClients(t *testing.T) {
	logger.InitLogger("error")
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&models.EasytierSetting{}, &models.EasytierDevice{}, &models.EasytierGroup{}, &models.EasytierRevokedIP{}); err != nil {
		t.Fatal(err)
	}
	setting := models.EasytierSetting{
		Enabled: true, ListenPort: 11010, VirtualIP: "10.144.144.1", NetworkName: "easylan",
		RpcPortal: "127.0.0.1:15888", AdminTCPPorts: "1-65535", AdminUDPPorts: "1-65535",
	}
	if err := db.Create(&setting).Error; err != nil {
		t.Fatal(err)
	}
	svc := New(
		dao.NewEasytierSettingDAO(db),
		dao.NewEasytierDeviceDAO(db),
		dao.NewEasytierGroupDAO(db),
		nil, nil,
		t.TempDir(), "", "", 8080,
	)
	actor := service.Actor{Username: "scale-test", Path: "test/scale"}

	const total = 250
	start := time.Now()
	ids := make([]int, 0, total)
	for i := 1; i <= total; i++ {
		res := svc.DeviceCreate(actor, DeviceCreateRequest{Name: fmt.Sprintf("player-%03d", i)})
		if res.Code != 200 {
			t.Fatalf("create #%d failed: code=%d msg=%v args=%v", i, res.Code, res.Msg, res.MsgArgs)
		}
		ids = append(ids, res.Data.(DeviceView).ID)
	}
	t.Logf("created %d devices in %s (%.1fms each)", total, time.Since(start), float64(time.Since(start).Microseconds())/1000/total)

	devices, err := svc.deviceDao.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(devices) != total {
		t.Fatalf("device count = %d, want %d", len(devices), total)
	}
	secrets, ips := map[string]bool{}, map[string]bool{}
	for _, d := range devices {
		if d.DeviceSecret == "" {
			t.Fatalf("device %d (%s) has empty secret", d.ID, d.Name)
		}
		if secrets[d.DeviceSecret] {
			t.Fatalf("duplicate device secret at device %d", d.ID)
		}
		secrets[d.DeviceSecret] = true
		if ips[d.VirtualIP] {
			t.Fatalf("duplicate virtual IP %s", d.VirtualIP)
		}
		ips[d.VirtualIP] = true
	}
	// 登记设备永不自动成为管理员：250 台普通设备无一管理员
	adminCount := 0
	for _, d := range devices {
		if d.IsAdmin {
			adminCount++
		}
	}
	if adminCount != 0 {
		t.Fatalf("registered devices unexpectedly include %d admins, want 0", adminCount)
	}

	settingNow, _ := svc.settingDao.Get()
	buildStart := time.Now()
	cfg, err := svc.buildConfig(settingNow)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("buildConfig for %d devices took %s", len(cfg.Devices), time.Since(buildStart))
	if len(cfg.Devices) != total {
		t.Fatalf("roster size = %d, want %d", len(cfg.Devices), total)
	}
	out, err := et.RenderConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(out, "peer_secrets"); n != 1 {
		t.Fatalf("peer_secrets line count = %d", n)
	}
	t.Logf("rendered hub config bytes = %d", len(out))

	// 组订阅：default 组下发全部 250 行（管理员由 ensureDefaultAdminDevice 单独创建，不在登记范围内）
	grp, err := svc.groupDao.GetByName(et.GroupDefault)
	if err != nil {
		t.Fatal(err)
	}
	content, code := svc.GroupSubscribeConfig(grp.SubscribeToken, "203.0.113.9", "", "easytier")
	if code != 200 {
		t.Fatalf("group subscribe code = %d", code)
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(content))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Count(strings.TrimSpace(string(raw)), "\n") + 1
	if lines != total {
		t.Fatalf("group subscribe lines = %d, want %d", lines, total)
	}
	t.Logf("group subscribe lines = %d", lines)

	// 管理操作：禁用 20 台、轮换 10 台密钥、删除 10 台
	secretBefore := map[int]string{}
	for _, d := range cfg.Devices {
		secretBefore[d.ID] = d.Secret
	}
	opsStart := time.Now()
	for i := 0; i < 20; i++ {
		off := false
		res := svc.DeviceUpdate(actor, DeviceUpdateRequest{ID: ids[10+i], Enabled: &off})
		if res.Code != 200 {
			t.Fatalf("disable #%d failed: %d %v", ids[10+i], res.Code, res.MsgArgs)
		}
	}
	rot := true
	for i := 0; i < 10; i++ {
		res := svc.DeviceUpdate(actor, DeviceUpdateRequest{ID: ids[40+i], RotateSecret: &rot})
		if res.Code != 200 {
			t.Fatalf("rotate #%d failed: %d %v", ids[40+i], res.Code, res.MsgArgs)
		}
	}
	for i := 0; i < 10; i++ {
		res := svc.DeviceDelete(actor, DeviceIDRequest{ID: ids[60+i]})
		if res.Code != 200 {
			t.Fatalf("delete #%d failed: %d %v", ids[60+i], res.Code, res.MsgArgs)
		}
	}
	t.Logf("40 admin ops took %s", time.Since(opsStart))

	cfg2, err := svc.buildConfig(settingNow)
	if err != nil {
		t.Fatal(err)
	}
	enabledCount := 0
	for _, d := range cfg2.Devices {
		if d.Enabled {
			enabledCount++
		}
	}
	// 名册只含启用设备：250 - 20 禁用 - 10 删除 = 220
	if enabledCount != total-30 {
		t.Fatalf("enabled roster = %d, want %d", enabledCount, total-30)
	}
	byID := map[int]et.Device{}
	for _, d := range cfg2.Devices {
		byID[d.ID] = d
	}
	for i := 0; i < 10; i++ {
		id := ids[40+i]
		if byID[id].Secret == secretBefore[id] || byID[id].Secret == "" {
			t.Fatalf("rotated device %d secret did not change", id)
		}
	}
	// 删除设备 IP 已入墓碑且不在名册
	revoked, err := svc.deviceDao.RevokedIPs()
	if err != nil {
		t.Fatal(err)
	}
	if len(revoked) != 10 {
		t.Fatalf("revoked tombstones = %d, want 10", len(revoked))
	}
	t.Logf("scale test ok: %d created, %d enabled in roster", total, enabledCount)

	// 默认管理员设备：启动路径确保创建且幂等（近满网段时 IP 仍可分配——本测试禁用/删除腾出的地址中取未入墓碑者）
	admin1, created, err := svc.ensureDefaultAdminDevice(settingNow)
	if err != nil {
		t.Fatal(err)
	}
	if !created || !admin1.IsAdmin || admin1.Group != "admin" || admin1.DeviceSecret == "" || admin1.SubscribeToken == "" {
		t.Fatalf("default admin = %+v created=%v", admin1, created)
	}
	admin2, created2, err := svc.ensureDefaultAdminDevice(settingNow)
	if err != nil {
		t.Fatal(err)
	}
	if created2 || admin2.ID != admin1.ID {
		t.Fatalf("ensureDefaultAdminDevice not idempotent: %+v vs %+v", admin1, admin2)
	}
	t.Logf("default admin device ok: name=%s ip=%s", admin1.Name, admin1.VirtualIP)
}

// TestBatchCreateDevices 批量创建：一次建多台各自独立密钥，二次批量命名不与已有重名。
func TestBatchCreateDevices(t *testing.T) {
	logger.InitLogger("error")
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&models.EasytierSetting{}, &models.EasytierDevice{}, &models.EasytierGroup{}, &models.EasytierRevokedIP{}); err != nil {
		t.Fatal(err)
	}
	setting := models.EasytierSetting{
		Enabled: true, ListenPort: 11010, VirtualIP: "10.144.144.1", NetworkName: "easylan",
		RpcPortal: "127.0.0.1:15888", AdminTCPPorts: "1-65535", AdminUDPPorts: "1-65535",
	}
	if err := db.Create(&setting).Error; err != nil {
		t.Fatal(err)
	}
	svc := New(dao.NewEasytierSettingDAO(db), dao.NewEasytierDeviceDAO(db), dao.NewEasytierGroupDAO(db), nil, nil, t.TempDir(), "", "", 8080)
	actor := service.Actor{Username: "batch-test", Path: "test/batch"}

	res := svc.DeviceBatchCreate(actor, DeviceBatchCreateRequest{NamePrefix: "playerx", Count: 30})
	if res.Code != 200 {
		t.Fatalf("batch create failed: %d %v", res.Code, res.MsgArgs)
	}
	data := res.Data.(DeviceBatchCreateData)
	if data.Created != 30 || len(data.Devices) != 30 {
		t.Fatalf("created = %d (%d views)", data.Created, len(data.Devices))
	}
	secrets := map[string]bool{}
	for i, d := range data.Devices {
		want := fmt.Sprintf("playerx-%03d", i+1)
		if d.Name != want {
			t.Fatalf("device #%d name = %s, want %s", i, d.Name, want)
		}
		if d.DeviceSecret == "" || secrets[d.DeviceSecret] {
			t.Fatalf("device %s secret empty/duplicate", d.Name)
		}
		secrets[d.DeviceSecret] = true
	}
	// 强制起始 IP：地址从指定值起依次递增，逐台强制生效
	resF := svc.DeviceBatchCreate(actor, DeviceBatchCreateRequest{NamePrefix: "fixed", Count: 3, StartIP: "10.144.144.100"})
	if resF.Code != 200 {
		t.Fatalf("forced-ip batch failed: %d %v", resF.Code, resF.MsgArgs)
	}
	for i, d := range resF.Data.(DeviceBatchCreateData).Devices {
		want := fmt.Sprintf("10.144.144.%d", 100+i)
		if d.VirtualIP != want {
			t.Fatalf("forced device #%d ip = %s want %s", i, d.VirtualIP, want)
		}
	}
	// 起始 IP 冲突（已被占用）时整批拒绝
	resC := svc.DeviceBatchCreate(actor, DeviceBatchCreateRequest{NamePrefix: "conflict", Count: 2, StartIP: "10.144.144.100"})
	if resC.Code == 200 {
		t.Fatal("occupied start IP should be rejected")
	}
	// 再批量 5 台命名续号不重名
	res2 := svc.DeviceBatchCreate(actor, DeviceBatchCreateRequest{NamePrefix: "playerx", Count: 5})
	if res2.Code != 200 {
		t.Fatalf("second batch failed: %d %v", res2.Code, res2.MsgArgs)
	}
	for i, d := range res2.Data.(DeviceBatchCreateData).Devices {
		want := fmt.Sprintf("playerx-%03d", 31+i)
		if d.Name != want {
			t.Fatalf("second batch #%d name = %s, want %s", i, d.Name, want)
		}
	}
	devices, _ := svc.deviceDao.List()
	if len(devices) != 38 { // 30 自动 + 3 强制起始 IP + 5 续号
		t.Fatalf("total devices = %d, want 38", len(devices))
	}
}
