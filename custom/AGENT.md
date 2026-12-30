# AGENT.md（本仓库本地定制专用，优先级低于仓库根目录 AGENTS.md 的代码规范）

> 给后续在本仓库工作的 agent 看的操作手册：**如何加功能，同时保证上游更新能低冲突同步。**
> 代码分层、错误码、i18n、lite 独立性等硬约束以根目录 `AGENTS.md` 为准，本文只补充「本地 fork 的分支与同步纪律」。
> 本 fork 的 `README.md` 顶部已说明：本仓库不是 DMP 原仓库，是基于上游的第三方定制版面板，面向 Simpfun 容器运行环境；定制代码只落在 `custom` 分支。
> 功能清单与模块细节见同目录 `README.md`。

## 0. 先读什么（每次任务开始）

1. 根目录 `AGENTS.md`（上游规范：三文件 app 层、service 不碰 gin、错误码唯一、lite 不 import 主程序等）
2. 本文件（本地分支/同步纪律）
3. `./custom/status.sh` 输出（当前分支、落后上游数、本地改动足迹）
4. `git status`、`git log --oneline upstream/master..custom`（确认已有定制，不覆盖他人未提交改动）

## 1. 分支与远端模型（硬约束）

| 名称 | 规则 |
|---|---|
| `upstream` 远端 | 官方原仓库 `miracleEverywhere/dst-management-platform-api`。只 `fetch`，**禁止 push** |
| `origin` 远端 | 本项目的 fork：`https://github.com/QEStudio/dst-management-platform-api.git`。只推送 `custom` 或用户的 feature 分支；禁止向 `upstream` 推送 |
| `master` | 上游纯镜像。**禁止在其上写任何自有代码/提交**，只能 `git merge --ff-only upstream/master` 快进 |
| `custom` | 本地定制的集成分支（已推送 `origin/custom` 并设置跟踪）。所有自有改动最终落在这里；GitHub 仓库默认分支应设为 `custom` |
| `feature/<name>` | 每个新功能从 `custom` 切出，完成后 merge 回 `custom`。一个功能一个分支，不要把多个无关功能攒在一个分支 |
| `custom-backup-*` | 同步脚本自动生成的备份分支，不要删除，除非用户明确要求 |

如果当前不在 `custom`/`feature/*`（例如在 `master`），先停下切分支，不要在 `master` 上直接改文件。

## 2. 核心原则：让冲突面积最小

判断标准：`git diff --name-status upstream/master...custom` 里 `M`（修改上游已有文件）的文件越少越好，`A`（新增文件）几乎不会冲突。

加功能时按此优先级选落点：

1. **先新增**：新模块 = 新建 `service/<m>/`、`app/<m>/`（恰好 `handler.go`/`router.go`/`utils.go` 三文件）、`i18n/<m>.go`，不命中上游文件。
2. **复用已有模块**：给已有模块加接口时，只在 `service/<m>/` 加方法、`app/<m>/handler.go`+`router.go` 加路由、该模块已有 i18n 表加词条、现有号段加错误码。
3. **接线点才改老文件**，且只加小段、独立成行：
   - `cmd/dmp/run.go`：构造 Service + `NewHandler(svc).RegisterRoutes(r)`
   - `i18n/i18n.go` 的 `codeTables`：加一行模块映射
   - `constant/codes.go`：加 `CodeXxx` 常量（一原因一码、新模块用新号段）
   - `constant/code_registry.go`：`Registry` 加一条 → 必须 `make codes`
   - `database/db/database.go` 的 `AllTables`：新模型加一行
4. **实在要改 `dst/`、`scheduler/`、`middleware/` 等核心逻辑**：先确认没有现成导出函数/接口可复用；改动收敛到单个函数、单独一个提交，提交信息写清「为何必须改核心」。不要顺手重构、批量改名、格式化无关文件。

禁止：

- 手改 `embedFS/dist/`、`lite/dist-lite/` 内带哈希的构建产物（前端产物整体替换才行，单独提交）
- 改 `embedFS/luajit/*.so`、改写 `go.mod/go.sum`（除非依赖确有变化且 `go mod tidy` 后审查差异）
- 把数据库、日志、`dmp_files/`、`data/`、二进制 `dmp`、密钥（JWT secret、`.secret` 等）提交进仓库
- 把多个无关改动塞进一个提交，或把整条功能线压成单个巨型提交（rebase 时无法逐个取舍）

## 3. 加一个新功能的标准流程（主程序）

```bash
git switch custom && git pull --ff-only origin custom   # 确保基线最新
git switch -c feature/<name>
```

1. **错误码** → `constant/codes.go` + `code_registry.go` → `make codes` → `make codes-verify`
2. **词条** → `i18n/<m>.go`，zh/en 同时维护；新模块在 `i18n/i18n.go:codeTables` 登记
3. **业务** → `service/<m>/`（可多文件；不 import gin/app/i18n/middleware；返回 `service.Result`）
   - 需要新表：`database/models/<x>.go` + `database/dao/<x>.go` + 登记 `AllTables`
4. **HTTP** → `app/<m>/` 三文件；handler 只绑参 → `middleware.Actor(c)` → 调 service → `message.Respond(c, result)`
   - 路由挂 `constant.ApiVersion`，按需 `middleware.TokenCheck()` / `AdminOnly()`
   - 新增 SSE/下载/流式接口时，同步检查 `cmd/dmp/run.go` 的 gzip 排除名单
5. **接线** → `cmd/dmp/run.go` 一处小改（见第 2 节）
6. **前端**（如有）→ 在前端仓库 `../dst-management-platform-web` 的本地 `custom` 分支开发，构建后在前端仓库执行 `./custom/build-to-backend.sh standard`（或 `lite`/`all`）替换 `embedFS/dist/` 或 `lite/dist-lite/`，产物在本仓库单独成提交并注明来源版本
7. **验证**（见第 6 节）→ 通过后 merge 回 `custom`：

```bash
git switch custom && git merge --no-ff feature/<name>
```

### lite 版决策（每次都要显式判断并写进交付说明）

- 需求契约与主程序相同（登录、房间/世界配置、日志、命令执行字段等）时，评估 `lite/` 是否也要同步；lite 只用标准库、JSON 单文件库、中文文案（`lite/api/response.go` 的 `writeJSON`），**禁止 import 主程序包**，复用逻辑只能复制进 `lite/utils/`。
- lite 写接口必须走 `withWriteLock`，且锁内不能再 `DB.Read()`/二次加锁；注意内存预算（尾读日志、不整文件读入）。
- 与 lite 无关的功能不要硬塞进 lite。

## 4. 同步上游更新的标准流程

```bash
git switch custom
./custom/status.sh                          # 体检：落后数 + 本地足迹
./custom/sync-upstream.sh --dry-run         # 预演：只看上游改了哪些文件
./custom/sync-upstream.sh --check          # 正式：快进 master → 同步 custom（auto：已跟踪远端则 merge）→ make check
```

脚本行为：fetch upstream → `master` 仅 `--ff-only` 到 `upstream/master` → 建 `custom-backup-<时间>` → `custom` 同步到新 `master`。默认 `--mode=auto`：`custom` 已配置远端跟踪（本仓库已推送 origin/custom）时自动 merge，避免改写已推送历史；仅本地未推送时才 rebase。`--push` 只在确认 `origin` 是用户 fork 时才用。

冲突处理：

- 先 `git status` 看冲突文件，通常只有接线点文件（`run.go`/`code_registry.go`/`AllTables` 附近）——两边都加了一行时手动合并保留双方，`git add` 后按当前模式继续：merge 用 `git merge --continue`，rebase 用 `git rebase --continue`。
- 核心逻辑冲突：逐个提交判断「保留上游修正」还是「保留本地定制」，不要无脑 `--ours/--theirs` 整文件覆盖。
- 放弃本次同步：merge 用 `git merge --abort`，rebase 用 `git rebase --abort`；任何情况下不要删除备份分支、不要 `reset --hard` 丢定制。

同步后必做：`make check` + 构建一次后端（第 6 节）。**不要用面板内的官方自更新升级定制版**（它会下载官方二进制覆盖定制代码）；定制版升级 = git 同步 + 重新编译。

## 5. 提交纪律

- 标题前缀：`feat(<module>):` / `fix(<module>):` / `chore(custom):`，正文写清改了哪些接线点文件
- 一个提交一个主题；后端代码、前端产物、文档生成物（如 `docs/error-codes.md`）可同提交但不要混入无关格式化
- 改动过的文件先 `gofmt -w`；改了错误码必跑 `make codes`
- 未经用户明确要求：不创建 tag、不发布、不推送远端、不启动/停止真实 DST 服务（会动 `screen` 会话与 `~/.klei/DoNotStarveTogether`）

## 6. 验证要求（最小充分）

| 改动范围 | 必跑 |
|---|---|
| 任意 Go 文件 | `gofmt -w <files>` + `make check` |
| `constant/codes.go`/`code_registry.go` | `make codes` 后 `make codes-verify` |
| 入口/路由/嵌入资源/发布 | `CGO_ENABLED=0 go build -ldflags '-s -w' -o /tmp/dmp ./cmd/dmp` |
| `lite/` 或流水线 | `CGO_ENABLED=0 go build -ldflags '-s -w' -o /tmp/dmp-lite ./cmd/dmp-lite` |
| 仅文档/脚本 | `bash -n custom/*.sh` + `./custom/status.sh` 足迹无新增 `M` |

- 仓库没有 `_test.go`，不要为普通改动新增测试文件（见根目录 `.agents/skills/no-test`）。
- **不要移除或改写 `README.md` 顶部的定制版声明**（非原仓库、基于上游、面向 Simpfun 容器运行环境）；可以补充，但不要删除原有声明和上游链接。
- 本仓库 `origin` 是 `QEStudio/dst-management-platform-api`，不是上游；除非用户明确要求，不要改写或删除 `README.md` 以外的上游说明性内容。
- 沙箱构建若因 Go 缓存失败，用 `GOCACHE=/tmp/gocache` 重试。
- 交付时简要列出：改了什么、用哪个分支、跑了哪些验证、哪些未验证及原因。

## 7. 场景速查

| 情况 | 做法 |
|---|---|
| 给已有模块加个接口 | `feature/<name>`：service 加方法 + handler/router 加路由 + 错误码/词条；不新建模块 |
| 全新的独立功能 | 新建模块（第 3 节全流程），新号段错误码 |
| 只改行为不加接口（如改文案、默认值） | 优先改配置/i18n/数据，而非改核心函数；改不动才动 `dst/` 等并单独提交 |
| 上游已实现你本地的功能 | 同步时该提交可能与上游重复：rebase 冲突处优先保留上游实现，删本地重复提交 |
| 用户要推送 fork | 确认在 `custom` 或 feature 分支后 `git push origin <分支>`；`master` 不推、不往 `upstream` 推任何东西 |
