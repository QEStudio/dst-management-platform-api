# 本地定制说明（custom 分支）

> 本目录是相对上游 `miracleEverywhere/dst-management-platform-api` 的**自有部分**，
> 除本目录外不要假设有任何本地改动。仓库根目录的 `AGENTS.md` 是上游的开发规范，
> 所有代码改动必须先读它。**Agent 请先读同目录的 [`AGENT.md`](AGENT.md)**（本地分支/同步纪律）。

## 分支与远端策略（保证后续上游更新可无痛同步）

| 名称 | 是什么 | 规则 |
|---|---|---|
| `upstream` 远端 | 上游原仓库（clone 时的 origin，已改名） | 只 fetch，不 push |
| `master` 分支 | 上游镜像 | **只快进**到 `upstream/master`，不放任何自有提交 |
| `custom` 分支 | 我们全部的定制 | 所有自有改动（含本目录）只进这个分支 |
| `feature/<名字>` | 单个新功能的主题分支 | 从 `custom` 切出，做完 merge 回 `custom`；一个功能一个分支、一个主题一个提交系列 |
| `origin` 远端 | 本项目的 GitHub fork：`QEStudio/dst-management-platform-api` | 推 `custom`（及 `feature/*` 需要时），不要把 `custom` 推成 fork 的 master 镜像 |

同步上游一句话：

```bash
./custom/sync-upstream.sh --check   # fetch → 快进 master → 同步 custom（auto：已推送分支自动 merge，自动留备份分支）
./custom/status.sh                   # 先体检：落后几个提交、我们改了哪些上游文件
```

远端已配置好：

```bash
git remote -v
# origin   https://github.com/QEStudio/dst-management-platform-api.git   # 本项目的 fork
git push -u origin custom            # 只推 custom，不要推 master
```

GitHub 仓库首页默认分支建议设为 `custom`，这样访问仓库时能看到定制版 README；`master` 保持上游镜像。

### 为什么这样能少冲突

1. **新增文件不冲突，改老文件才冲突。** 所以新功能一律新建
   `service/<模块>/`、`app/<模块>/`、`i18n/<模块>.go` 等新文件（见下节），
   对上游老文件的改动只剩几处「接线点」，且每处保持小而独立。
2. **接线点清单**（每次同步前 `git diff --name-only upstream/master...custom`
   输出的 `M` 类文件就是这些，逐个与上游新提交对照即可）：
   `cmd/dmp/run.go`（注册路由/装配依赖）、`i18n/i18n.go`（`codeTables` 加一行）、
   `constant/codes.go` + `constant/code_registry.go`（新错误码）、
   `database/db/database.go`（新模型进 `AllTables`）。这些文件上游改动频率
   低、改动位置集中，rebase 时即使冲突也是机械合并（加一行）。
3. **不要把大改动摊进上游文件。** 需要改 `dst/`、`scheduler/` 等核心逻辑时，
   先问能不能做成新模块调用现有导出函数；实在要改，单独一个提交、改动尽量
   收敛在一个函数内并在提交信息注明，rebase 冲突时能整块取舍。
4. **前端不在本仓库。** `embedFS/dist/` 是独立前端仓库
   （本地 fork：`../dst-management-platform-web`，origin=QEStudio fork，upstream=miracleEverywhere；
   同样采用 `master` 镜像 + `custom` 分支）构建产物（含哈希文件名），**永远不要手改**；
   前端功能改前端仓库，构建后在前端仓库执行 `./custom/build-to-backend.sh standard`
   或 `lite` / `all` 整体替换分别对应的 `embedFS/dist/`、`lite/dist-lite/`，前端产物在后端仓库单独提交。
   精简版前端是 `lite/dist-lite/`，同理。

## 这个平台有什么功能（代码核对，版本 v3.2.4）

Go 1.27.5 后端，HTTP=Gin、存储=GORM+SQLite、调度=gocron、日志=Zap；
前端 Vue 构建产物以 `go:embed` 打进二进制。`ApiVersion=v3`
（`constant/system.go: Version=v3.2.4, ApiVersion=v3`）。

### 主程序 `cmd/dmp`（完整版，按 `app/<模块>/router.go` 的实际路由）

| 模块 | 功能 |
|---|---|
| `user` | 注册（可关）、登录限流、JWT、`AdminOnly` 权限、用户 CRUD、token 撤销、按权限下发菜单 |
| `room` | 多房间/集群：房间 CRUD、世界（森林/洞穴等）配置、`server.ini`/`cluster.ini`/`modoverrides.lua` 生成、存档 ZIP 导入、激活/停用（`screen` 拉起 DST 进程）、收藏模板一键应用、房间级 Webhook、自定义启动命令（管理员） |
| `dashboard` | 控制台执行游戏命令、系统/基础信息、连接码（加入码）读写、大厅状态检查 |
| `mod` | 创意工坊搜索/详情、模组下载（SteamCMD）、已下载列表、启停、配置项结构+取值编辑、单/批量删除、**全局屏蔽名单**（管理员，落盘 `banned_mods.txt`） |
| `logs` | 游戏日志/聊天日志读取、SSE 实时流、历史日志、下载、管理员清理 |
| `tools` | 备份 CRUD/恢复/下载、公告、地图渲染与玩家位置、DST 大厅搜索、集群令牌生成（管理员）、快照、TMI 作弊命令分类与执行、AI 对话设置（房间级+全局）、AI 关键词/向量索引重建 |
| `player` | 在线玩家、在线时长甘特图、黑/白名单与管理员名单管理、UID 映射、在线统计（饼图/折线）、聊天记录查询 |
| `platform` | 自定义 README、平台总览（管理员）、游戏版本、游戏一键安装/更新（SteamCMD，SSE 进度）、**平台自更新**（管理员，含回滚守护进程）、系统指标、全局设置、screen 会话列表/强杀、Webhook 测试与事件、**插件系统**（安装/启停/状态，管理员） |
| `cloud` | 云账号：登录、与本地账号绑定、游戏数据云端同步、云收藏、集群令牌/游戏管理员/预留位同步、云存档上传/列表/下载/导入 |
| `diagnosis` | AI 诊断：发起诊断会话（选范围/描述）、SSE 进度、历史记录、基于证据的修复动作提案与二次确认执行、复检；诊断专用大模型配置（管理员，与 AI 对话配置独立） |

支撑层：`dst/`（DST 进程/世界/模组/玩家/地图/日志的实际操作，含screen/SteamCMD
调用）、`aichat/`（游戏内 AI 对话监听、wiki 知识库解析、关键词+向量索引）、
`scheduler/`（全局任务：玩家采集、系统指标、游戏自动更新、公网 IP、临时模组
清理、版本检查；房间任务：定时备份/清理/重启）、`webhook/`（事件+ HMAC 签名
异步发送）、`cache/`（进程级缓存）、`middleware/`（JWT/权限/限流/缓存头）。

### 精简版 `cmd/dmp-lite`（`lite/`，独立实现）

只用标准库 `net/http` + JSON 单文件库（`dmp-lite.sdb`），目标内存 ~10MB，
只支持单集群 `~/.klei/DoNotStarveTogether/Cluster_1`：注册/登录/菜单、日志、
系统信息、玩家、游戏版本、房间及地面/洞穴配置、模组启停、连接码、执行命令。
前端从同级 `dist-lite/` 目录读（不嵌入二进制）。**与主程序零共享包**：
`lite/` 禁止 import `app/ cmd/ database/ dst/ scheduler/ i18n/` 等主程序包。

## 怎么加一个新功能（主程序，以新模块为例）

严格按仓库 `AGENTS.md` 的分层（这是上游的硬约束，同步时不要破坏）：

1. **错误码先行**（`constant/`）：新原因 → `codes.go` 加 `Code<模块>Xxx`
   常量（新模块用新号段，如已有 1000 用户…10000 诊断，顺延 11000），
   `code_registry.go` 的 `Registry` 加一条 `{Code, Const, Module, TextKey,
   Level, Hint}`。然后 `make codes` 生成 `docs/error-codes.md`，
   `make codes-verify` 必须通过。
2. **词条**（`i18n/<模块>.go`）：新建 `var <模块> = NewExtendedI18n(map...)`，
   zh/en 同时维护；在 `i18n/i18n.go` 的 `codeTables` 里加一行模块映射。
3. **业务层**（`service/<模块>/`，可多文件无 gin）：`type Service struct{...}`
   持有 DAO 等依赖，方法返回 `service.Result`
   （`Success/Msg/MsgF/Fail(code)/FailF/FailData`），永不碰 `*gin.Context`。
   需要新表：`database/models/<x>.go` + `database/dao/<x>.go`，并登记到
   `database/db/database.go` 的 `AllTables`（自动迁移）。
4. **HTTP 层**（`app/<模块>/`，**恰好三个文件**）：
   `utils.go`（`var message = i18n.<模块>` + `Handler/NewHandler`）、
   `handler.go`（只做绑参→`middleware.Actor(c)`→调 service→
   `message.Respond(c, result)`，不写业务）、
   `router.go`（`r.Group(constant.ApiVersion)` 下注册，按需挂
   `TokenCheck()`/`AdminOnly()`，SSE/下载类要同步检查 `run.go` 里 gzip 排除名单）。
5. **接线**（唯一改老文件的一步）：`cmd/dmp/run.go` 里构造 DAO→Service→
   `NewHandler(svc).RegisterRoutes(r)`，保持和相邻模块同样的写法。
6. **前端**：在前端仓库 `../dst-management-platform-web` 的本地 `custom` 分支开发，
   构建后在前端仓库执行 `./custom/build-to-backend.sh standard`（或 `lite`/`all`）替换
   `embedFS/dist/` 或 `lite/dist-lite/`，前端产物单独一个提交，不与后端代码混提。
7. **验证**：`gofmt -w` 改过的 Go 文件 → `make check`
   （codes-verify + gofmt 全仓 + `go vet ./...`）→ 构建
   `CGO_ENABLED=0 go build -o dmp ./cmd/dmp`。仓库无 `_test.go`（见
   `.agents/skills/no-test`），不要为普通改动新增测试文件；真机启停 DST
   不要作为默认验证（会动真实 `~/.klei` 和 screen 会话）。

已有模块内加接口（最常见）：跳过 2–3 的新建步骤，只在对应
`service/<模块>/` 加方法、`app/<模块>/handler.go`+`router.go` 加路由，
错误码进现有模块号段（类别：01–19 参数 / 21–39 权限 / 41–59 不存在 /
61–89 业务 / 91–99 内部），词条加进该模块已有的 i18n 表。

改 lite 版：只动 `lite/api/*` + `lite/utils/*` 两个目录，复用 `writeJSON`、
写接口必须走 `withWriteLock`，常驻内存敏感（尾读日志、不整文件读入）；
与主程序同一契约的改动要在交付说明里写明 lite 是否同步。

## 日常同步上游的完整流程

```bash
git switch custom
./custom/status.sh                  # 1. 体检：落后多少、我们的足迹有多大
./custom/sync-upstream.sh --dry-run # 2. 预演：只报告，不动分支
./custom/sync-upstream.sh --check   # 3. 正式同步并跑 make check
# 冲突时：解决 → git rebase --continue；实在不行 git rebase --abort 后
#         ./custom/sync-upstream.sh --mode=merge 改走合并路线
# 同步后务必重新构建验证（可选）：CGO_ENABLED=0 go build -o /tmp/dmp-test ./cmd/dmp
```

注意：平台自带的「网页端自更新」用的是官方 Release，不会更新我们这份定制代码；
定制版升级永远走上面的 git 同步 + 重新编译，不要点面板里的更新按钮覆盖二进制。

## EasyTier Hub 定制（当前版本的主要改动）

面板内置 EasyTier Hub：面板启动即拉起随包的 `easytier-core`（魔改版，含每设备密钥设备模式），强制模板无 TUN、`forward=false`、不中继；每台登记设备独立密钥与固定虚拟 IP（`/32` ACL 雕刻），未登记/已吊销设备连握手都完不成。客户端必须使用魔改版 EasyTier 核心，与原版协议不互通。

- 五类网络组：管理员组（全部非保护端口）、通用组（自动包含所有房间、不可达基础服务）、房间组（随房间创建/删除，`room-<id>`，跨房间不通）、自定义组（手动成员+可关联房间）、代理组（空入站、成员作出口跳板）。
- 设备订阅 + 组订阅；批量创建设备（可指定起始虚拟 IP）；虚拟网段大小可配；接入端口自动跟随 `SERVER_PORT` 或在面板手动指定。
- 创建房间时校验端口占用并预警冲突。
- 系统监控改造：容器（cgroup 限额）/宿主机双视角切换、紧凑双列图表、百分比轴固定 0–100%、采样频率可配（2–300 秒）；房间进程信息汇总。
- 定制声明弹窗：每次打开面板弹出；「我已知晓」只关本次；不打扰 1/3/7 天仅存本机 `localStorage`。
- 内置文档弹窗：文案声明尚未制作完整使用文档、原文档仅供参考且不以原文档为准。
- 已移除云账号登录与个人中心云页签；相关链接指向 QEStudio。
- 部署：`dst-no-privileges-install-script` 仓的 `install.sh` 支持引导三阶段（基础/游戏/面板）与一条命令部署（`bootstrap.sh`），自动下载本面板与 EasyTier 二进制（SHA256 校验，支持镜像），并在项目目录生成 `startup.sh`。
