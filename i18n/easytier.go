package i18n

// Easytier 是 EasyTier 模块的词条表：基础文案 + 本模块词条。
var Easytier = NewExtendedI18n(map[string]Text{
	"easytier bad request: %s":         {ZH: "EasyTier 参数错误: %s", EN: "EasyTier Bad Request: %s"},
	"easytier group not found":         {ZH: "网络组不存在", EN: "Network Group Not Found"},
	"easytier group already exists":    {ZH: "网络组名已存在", EN: "Network Group Already Exists"},
	"easytier builtin group protected": {ZH: "内置网络组受保护（不可删除/改名）", EN: "Built-in Network Group Is Protected"},
	"easytier group has devices: %s":   {ZH: "网络组 %s 里还有设备，无法删除", EN: "Network Group %s Still Has Devices"},
	"easytier device not found":        {ZH: "设备不存在", EN: "Device Not Found"},
	"easytier core not found: %s":      {ZH: "找不到 easytier-core: %s", EN: "easytier-core Not Found: %s"},
	"easytier not running":             {ZH: "EasyTier 服务器未在运行", EN: "EasyTier Server Is Not Running"},
	"easytier start fail: %s":          {ZH: "EasyTier 服务器启动失败: %s", EN: "Failed To Start EasyTier Server: %s"},
	"easytier stop fail: %s":           {ZH: "EasyTier 服务器停止失败: %s", EN: "Failed To Stop EasyTier Server: %s"},
	"easytier config invalid: %s":      {ZH: "EasyTier 配置校验失败: %s", EN: "Invalid EasyTier Config: %s"},
	"easytier cli fail: %s":            {ZH: "easytier-cli 调用失败: %s", EN: "easytier-cli Failed: %s"},
	"easytier apply acl fail: %s":      {ZH: "EasyTier ACL 热更新失败: %s", EN: "Failed To Apply EasyTier ACL: %s"},
	"easytier started":                 {ZH: "EasyTier 服务器已启动", EN: "EasyTier Server Started"},
	"easytier stopped":                 {ZH: "EasyTier 服务器已停止", EN: "EasyTier Server Stopped"},
	"easytier restarted":               {ZH: "EasyTier 服务器已重启", EN: "EasyTier Server Restarted"},
	"easytier acl applied":             {ZH: "EasyTier ACL 已热更新", EN: "EasyTier ACL Applied"},
	"easytier admin transferred":       {ZH: "管理员设备已转移", EN: "Admin Device Transferred"},
	"easytier group created":           {ZH: "网络组已新建", EN: "Network Group Created"},
	"easytier group updated":           {ZH: "网络组已更新", EN: "Network Group Updated"},
	"easytier group deleted":           {ZH: "网络组已删除", EN: "Network Group Deleted"},
	"easytier device created":          {ZH: "设备已登记", EN: "Device Created"},
	"easytier device updated":          {ZH: "设备已更新", EN: "Device Updated"},
	"easytier device deleted":          {ZH: "设备已删除", EN: "Device Deleted"},
})
