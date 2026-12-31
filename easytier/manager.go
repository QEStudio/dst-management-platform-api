package easytier

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"dst-management-platform-api/logger"
)

// Manager 管理 easytier-core 子进程的生命周期。
// 运行时文件（渲染配置、密钥、日志）全部收在 DMP 数据目录下的 easytier/
// 子目录（<dbpath>/easytier/），与仓库根目录的 server/ 目录隔离。
type Manager struct {
	mu           sync.Mutex
	runtimeDir   string
	coreOverride string
	cliOverride  string

	cmd        *exec.Cmd
	done       chan struct{}
	adoptedPid int // 面板被自更新 exec 原地替换（或被强杀）后接管的旧核心进程 pid，0 表示无
	startedAt  time.Time
	exitErr    string

	lastCore   string
	lastCli    string
	lastPortal string
}

// Status 是子进程运行态快照（不读数据库）。
type Status struct {
	Running    bool      `json:"running"`
	PID        int       `json:"pid"`
	StartedAt  time.Time `json:"startedAt"`
	ExitError  string    `json:"exitError,omitempty"`
	CorePath   string    `json:"corePath,omitempty"`
	CliPath    string    `json:"cliPath,omitempty"`
	RpcPortal  string    `json:"rpcPortal,omitempty"`
	ConfigFile string    `json:"configFile,omitempty"`
}

func NewManager(runtimeDir, coreOverride, cliOverride string) *Manager {
	return &Manager{runtimeDir: runtimeDir, coreOverride: coreOverride, cliOverride: cliOverride}
}

func (m *Manager) RuntimeDir() string { return m.runtimeDir }
func (m *Manager) ConfigFile() string { return filepath.Join(m.runtimeDir, "server.toml") }
func (m *Manager) ACLFile() string    { return filepath.Join(m.runtimeDir, "acl.toml") }
func (m *Manager) LogFile() string    { return filepath.Join(m.runtimeDir, "easytier.log") }
func (m *Manager) SecretFile() string { return filepath.Join(m.runtimeDir, ".secret") }

// WgKeyFile WireGuard 门户服务端私钥文件（base64 的 32 字节 X25519 私钥，0600）。
// 与网络密钥一样只存本机运行时目录、不进数据库；换了它所有已下发的 WG .conf 都须重下发。
func (m *Manager) WgKeyFile() string { return filepath.Join(m.runtimeDir, ".wgkey") }
func (m *Manager) PidFile() string   { return filepath.Join(m.runtimeDir, "easytier.pid") }

// AdminJoinFile 管理员接入信息文件（数据目录 easytier/admin-join.txt）：面板自动打印，
// 管理员据此接入组网并经隧道访问管理面板；含网络密钥，权限 0600。
func (m *Manager) AdminJoinFile() string { return filepath.Join(m.runtimeDir, "admin-join.txt") }

// tryAdoptLocked 尝试接管 pidfile 记录的旧核心进程：自更新用 syscall.Exec 原地换镜像、
// 或面板被 SIGKILL 时，子进程核心会继续跑而新进程对它一无所知；接管后状态与启停都以
// 这个真实进程为准，避免端口冲突再拉一个冲突进程。调用方须持有 m.mu。
func (m *Manager) tryAdoptLocked() bool {
	if m.cmd != nil || m.adoptedPid > 0 {
		return m.cmd != nil || m.adoptedPid > 0
	}
	data, err := os.ReadFile(m.PidFile())
	if err != nil {
		return false
	}
	pid, err := strconv.Atoi(string(trimSpaceBytes(data)))
	if err != nil || pid <= 0 || !processAlive(pid) {
		return false
	}
	if cmdline := processCmdline(pid); cmdline != "" {
		if !strings.Contains(cmdline, "easytier-core") || !strings.Contains(cmdline, "server.toml") {
			return false // pid 已被无关进程复用
		}
	}
	m.adoptedPid = pid
	if info, err := os.Stat(m.PidFile()); err == nil {
		m.startedAt = info.ModTime()
	}
	logger.Logger.Infof("EasyTier: 接管上一进程留下的 easytier-core, pid: %d", pid)
	return true
}

// EnsureSecret 读运行时目录里的网络密钥，不存在则生成（0600，仅本机保存，
// 与 server/start.sh 的 .secret 行为一致）。目录与文件都不存在时一并创建。
func (m *Manager) EnsureSecret() (string, error) {
	if err := os.MkdirAll(m.runtimeDir, 0700); err != nil {
		return "", fmt.Errorf("创建 EasyTier 运行时目录失败: %w", err)
	}
	path := m.SecretFile()
	if data, err := os.ReadFile(path); err == nil {
		secret := string(trimSpaceBytes(data))
		if secret != "" {
			if err := ValidateSecret(secret); err != nil {
				return "", fmt.Errorf("已保存的网络密钥不合法: %w", err)
			}
			return secret, nil
		}
	}
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("生成网络密钥失败: %w", err)
	}
	secret := hex.EncodeToString(buf)
	if err := os.WriteFile(path, []byte(secret), 0600); err != nil {
		return "", fmt.Errorf("保存网络密钥失败: %w", err)
	}
	_ = os.Chmod(path, 0600)
	return secret, nil
}

// SetSecret 把管理员在面板里设置的新网络密钥写入运行时密钥文件（0600）。
// 改密钥后已接入的客户端都会连不上（网络名/密钥不一致），须同步更新客户端配置，
// 运行中的核心也会在调用方随后触发重启时以新密钥重新渲染。
func (m *Manager) SetSecret(secret string) error {
	if err := ValidateSecret(secret); err != nil {
		return err
	}
	if err := os.MkdirAll(m.runtimeDir, 0700); err != nil {
		return fmt.Errorf("创建 EasyTier 运行时目录失败: %w", err)
	}
	if err := writeSecretFile(m.SecretFile(), secret); err != nil {
		return fmt.Errorf("保存网络密钥失败: %w", err)
	}
	return nil
}

// EnsureWgKey 读门户服务端私钥（base64），不存在则生成 X25519 密钥对并落盘（0600）。
func (m *Manager) EnsureWgKey() (string, error) {
	if err := os.MkdirAll(m.runtimeDir, 0700); err != nil {
		return "", fmt.Errorf("创建 EasyTier 运行时目录失败: %w", err)
	}
	path := m.WgKeyFile()
	if data, err := os.ReadFile(path); err == nil {
		if key := string(trimSpaceBytes(data)); key != "" {
			if err := ValidateWgKey(key); err != nil {
				return "", fmt.Errorf("已保存的 WireGuard 门户私钥不合法: %w", err)
			}
			return key, nil
		}
	}
	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return "", fmt.Errorf("生成 WireGuard 门户私钥失败: %w", err)
	}
	encoded := base64.StdEncoding.EncodeToString(key.Bytes())
	if err := writeSecretFile(path, encoded); err != nil {
		return "", fmt.Errorf("保存 WireGuard 门户私钥失败: %w", err)
	}
	return encoded, nil
}

func trimSpaceBytes(b []byte) []byte {
	start, end := 0, len(b)
	for start < end && (b[start] == ' ' || b[start] == '\t' || b[start] == '\n' || b[start] == '\r') {
		start++
	}
	for end > start && (b[end-1] == ' ' || b[end-1] == '\t' || b[end-1] == '\n' || b[end-1] == '\r') {
		end--
	}
	return b[start:end]
}

func isExecutable(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir() && info.Mode()&0111 != 0
}

func binName(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}

// ResolveBinaries 定位 easytier-core / easytier-cli。
// 优先级：显式设置（面板里填的路径 / 命令行参数）> 环境变量 > 可执行文件同级
// easytier/bin、server/bin > 工作目录 easytier/bin、server/bin、../server/bin。
// 这样本地开发（在 easylan 工作区里 go run）能直接复用 server/bin 的官方
// 二进制，但只是读取执行，不修改 server/ 目录。
func (m *Manager) ResolveBinaries(settingsCorePath string) (core, cli string, err error) {
	coreExplicit := settingsCorePath
	if coreExplicit == "" {
		coreExplicit = m.coreOverride
	}
	if coreExplicit == "" {
		coreExplicit = os.Getenv("DMP_EASYTIER_CORE")
	}
	cliExplicit := m.cliOverride
	if cliExplicit == "" {
		cliExplicit = os.Getenv("DMP_EASYTIER_CLI")
	}

	if coreExplicit != "" {
		if !isExecutable(coreExplicit) {
			return "", "", fmt.Errorf("easytier-core 路径不可执行: %s", coreExplicit)
		}
		core = coreExplicit
	} else {
		for _, cand := range binaryCandidates("easytier-core") {
			if isExecutable(cand) {
				core = cand
				break
			}
		}
		if core == "" {
			return "", "", fmt.Errorf("找不到 easytier-core：请安装官方二进制到 easytier/bin 或 server/bin，或在面板设置/命令行参数里指定路径")
		}
	}

	if cliExplicit != "" {
		if !isExecutable(cliExplicit) {
			return "", "", fmt.Errorf("easytier-cli 路径不可执行: %s", cliExplicit)
		}
		cli = cliExplicit
	} else {
		sibling := filepath.Join(filepath.Dir(core), binName("easytier-cli"))
		if isExecutable(sibling) {
			cli = sibling
		} else {
			for _, cand := range binaryCandidates("easytier-cli") {
				if isExecutable(cand) {
					cli = cand
					break
				}
			}
		}
	}
	return core, cli, nil
}

func binaryCandidates(name string) []string {
	file := binName(name)
	dirs := []string{}
	if exe, err := os.Executable(); err == nil {
		exeDir := filepath.Dir(exe)
		dirs = append(dirs,
			exeDir, // 打包部署：fork easytier-core 与面板可执行文件放同级目录
			filepath.Join(exeDir, "easytier", "bin"),
			filepath.Join(exeDir, "server", "bin"),
			filepath.Join(exeDir, "..", "server", "bin"),
		)
	}
	if cwd, err := os.Getwd(); err == nil {
		dirs = append(dirs,
			filepath.Join(cwd, "easytier", "bin"),
			filepath.Join(cwd, "server", "bin"),
			filepath.Join(cwd, "..", "server", "bin"),
		)
	}
	out := make([]string, 0, len(dirs))
	for _, d := range dirs {
		out = append(out, filepath.Join(d, file))
	}
	return out
}

// Cli 返回连向当前核心 RPC 管理口的 CLI 客户端（核心未运行也可构造，调用时会报错）。
func (m *Manager) Cli() (*Cli, error) {
	m.mu.Lock()
	core, cliPath, portal := m.lastCore, m.lastCli, m.lastPortal
	m.mu.Unlock()
	if cliPath == "" || !isExecutable(cliPath) {
		var err error
		core, cliPath, err = m.ResolveBinaries("")
		if err != nil {
			return nil, err
		}
		_ = core
	}
	if portal == "" {
		portal = DefaultRPCPortal
	}
	return NewCli(cliPath, portal), nil
}

func (m *Manager) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.tryAdoptLocked()
	st := Status{
		ExitError:  m.exitErr,
		CorePath:   m.lastCore,
		CliPath:    m.lastCli,
		RpcPortal:  m.lastPortal,
		ConfigFile: m.ConfigFile(),
	}
	if m.cmd != nil && m.cmd.Process != nil {
		st.Running = true
		st.PID = m.cmd.Process.Pid
		st.StartedAt = m.startedAt
	} else if m.adoptedPid > 0 && processAlive(m.adoptedPid) {
		st.Running = true
		st.PID = m.adoptedPid
		st.StartedAt = m.startedAt
	} else {
		m.adoptedPid = 0
	}
	if st.CliPath == "" {
		// 进程还没起时也尽量给出探测到的路径，方便面板设置页排障
		if core, cli, err := m.ResolveBinaries(""); err == nil {
			if st.CorePath == "" {
				st.CorePath = core
			}
			st.CliPath = cli
		}
	}
	if st.RpcPortal == "" {
		st.RpcPortal = DefaultRPCPortal
	}
	return st
}

// Running 当前是否有子进程在跑（含接管的上一进程）
func (m *Manager) Running() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cmd != nil && m.cmd.Process != nil {
		return true
	}
	if m.adoptedPid > 0 && processAlive(m.adoptedPid) {
		return true
	}
	m.adoptedPid = 0
	return false
}

// Start 渲染配置、校验后拉起 easytier-core。重复启动是幂等的（已运行直接返回）。
func (m *Manager) Start(cfg Config) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cmd != nil && m.cmd.Process != nil {
		return nil
	}
	if m.tryAdoptLocked() && m.adoptedPid > 0 {
		// 上一进程（自更新 exec / 强杀后面板重启）留下的核心还在跑且配置未被要求换代时直接接管；
		// 设置变更走 Restart（先 Stop 再 Start），不会误用旧配置。
		m.lastPortal = cfg.RpcPortal
		return nil
	}
	if err := ValidateSettings(cfg.Settings, cfg.MgmtPort); err != nil {
		return fmt.Errorf("设置校验失败: %w", err)
	}
	if cfg.NetworkSecret == "" {
		secret, err := m.ensureSecretLocked()
		if err != nil {
			return err
		}
		cfg.NetworkSecret = secret
	}
	core, cli, err := m.ResolveBinaries(cfg.CorePath)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(m.runtimeDir, 0700); err != nil {
		return fmt.Errorf("创建 EasyTier 运行时目录失败: %w", err)
	}
	// 门户启用但调用方没注入私钥时，在这里补齐（service.buildConfig 正常会已注入）
	if cfg.WgEnabled && strings.TrimSpace(cfg.WgPrivateKey) == "" {
		wgKey, err := m.EnsureWgKey()
		if err != nil {
			return err
		}
		cfg.WgPrivateKey = wgKey
	}
	rendered, err := RenderConfig(cfg)
	if err != nil {
		return err
	}
	cfgPath := m.ConfigFile()
	if err := writeSecretFile(cfgPath, rendered); err != nil {
		return fmt.Errorf("写入 EasyTier 配置失败: %w", err)
	}
	// 管理员接入信息文件顺手刷新（失败不阻启动：核心配置本身已落盘）
	if _, err := m.WriteAdminJoinInfo(cfg); err != nil {
		logger.Logger.Warnf("写入管理员接入信息文件失败, err: %v", err)
	}
	// 先做语法/语义校验，校验不过不拉进程、直接把官方报错带回来
	check := exec.Command(core, "--check-config", "--config-file", cfgPath)
	if out, err := check.CombinedOutput(); err != nil {
		return fmt.Errorf("easytier-core --check-config 失败: %w: %s", err, string(out))
	}

	logFile, err := os.OpenFile(m.LogFile(), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
	if err != nil {
		return fmt.Errorf("打开 EasyTier 日志失败: %w", err)
	}
	cmd := exec.Command(core, "--config-file", cfgPath, "--rpc-portal", cfg.RpcPortal)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	setProcessGroup(cmd)
	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		return fmt.Errorf("启动 easytier-core 失败: %w", err)
	}
	m.cmd = cmd
	m.done = make(chan struct{})
	m.startedAt = time.Now()
	m.exitErr = ""
	m.lastCore = core
	m.lastCli = cli
	m.lastPortal = cfg.RpcPortal
	// pidfile 供面板被 exec 自更新/SIGKILL 后重启时接管该进程（见 tryAdoptLocked）
	if err := os.WriteFile(m.PidFile(), []byte(strconv.Itoa(cmd.Process.Pid)), 0644); err != nil {
		logger.Logger.Warnf("写入 easytier pidfile 失败, err: %v", err)
	}
	done := m.done
	go func() {
		err := cmd.Wait()
		_ = logFile.Close()
		m.mu.Lock()
		if m.cmd == cmd {
			m.cmd = nil
		}
		if data, err := os.ReadFile(m.PidFile()); err == nil && string(trimSpaceBytes(data)) == strconv.Itoa(cmd.Process.Pid) {
			_ = os.Remove(m.PidFile())
		}
		if err != nil {
			m.exitErr = err.Error()
			logger.Logger.Errorf("easytier-core 已退出, err: %v, 日志: %s", err, m.LogFile())
		} else {
			logger.Logger.Info("easytier-core 已退出")
		}
		close(done)
		m.mu.Unlock()
	}()
	logger.Logger.Infof("EasyTier 服务器已启动, pid: %d, 虚拟IP: %s, 监听 udp://0.0.0.0:%d", cmd.Process.Pid, cfg.VirtualIP, cfg.ListenPort)
	return nil
}

func (m *Manager) ensureSecretLocked() (string, error) {
	// 调用方已持有 m.mu，这里不能走会再次加锁的 EnsureSecret
	if err := os.MkdirAll(m.runtimeDir, 0700); err != nil {
		return "", fmt.Errorf("创建 EasyTier 运行时目录失败: %w", err)
	}
	if data, err := os.ReadFile(m.SecretFile()); err == nil {
		if secret := string(trimSpaceBytes(data)); secret != "" {
			return secret, nil
		}
	}
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("生成网络密钥失败: %w", err)
	}
	secret := hex.EncodeToString(buf)
	if err := writeSecretFile(m.SecretFile(), secret); err != nil {
		return "", fmt.Errorf("保存网络密钥失败: %w", err)
	}
	return secret, nil
}

func writeSecretFile(path, content string) error {
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		return err
	}
	// 文件已存在时 WriteFile 不会修正权限，显式收紧
	return os.Chmod(path, 0600)
}

// Stop 优雅停掉子进程（SIGTERM 进程组），超时强杀。未运行返回 nil。
// 接管的旧进程没有子进程句柄，按 pid 进程组发信号并轮询退出。
func (m *Manager) Stop() error {
	m.mu.Lock()
	cmd := m.cmd
	done := m.done
	adoptedPid := m.adoptedPid
	m.mu.Unlock()
	if (cmd == nil || cmd.Process == nil) && adoptedPid > 0 {
		_ = terminatePIDGroup(adoptedPid, false)
		deadline := time.Now().Add(5 * time.Second)
		for processAlive(adoptedPid) && time.Now().Before(deadline) {
			time.Sleep(50 * time.Millisecond)
		}
		if processAlive(adoptedPid) {
			if err := terminatePIDGroup(adoptedPid, true); err != nil {
				return fmt.Errorf("强制结束被接管的 easytier-core 失败: %w", err)
			}
			deadline = time.Now().Add(3 * time.Second)
			for processAlive(adoptedPid) && time.Now().Before(deadline) {
				time.Sleep(50 * time.Millisecond)
			}
		}
		if processAlive(adoptedPid) {
			return fmt.Errorf("等待被接管的 easytier-core 退出超时")
		}
		m.mu.Lock()
		m.adoptedPid = 0
		m.mu.Unlock()
		_ = os.Remove(m.PidFile())
		return nil
	}
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	if err := terminateProcess(cmd, false); err != nil {
		logger.Logger.Warnf("SIGTERM easytier-core 失败, err: %v", err)
	}
	select {
	case <-done:
		return nil
	case <-time.After(5 * time.Second):
	}
	if err := terminateProcess(cmd, true); err != nil {
		return fmt.Errorf("强制结束 easytier-core 失败: %w", err)
	}
	select {
	case <-done:
		return nil
	case <-time.After(3 * time.Second):
		return fmt.Errorf("等待 easytier-core 退出超时")
	}
}

// Restart 停掉再按新配置启动（设置里影响监听/虚拟IP/网络身份的字段变更后调用）。
func (m *Manager) Restart(cfg Config) error {
	if err := m.Stop(); err != nil {
		return err
	}
	return m.Start(cfg)
}

// WriteACLFile 渲染当前 ACL 写到运行时目录，返回文件路径（供 easytier-cli acl set @file）。
func (m *Manager) WriteACLFile(cfg Config) (string, error) {
	if err := os.MkdirAll(m.runtimeDir, 0700); err != nil {
		return "", fmt.Errorf("创建 EasyTier 运行时目录失败: %w", err)
	}
	acl, err := RenderACL(cfg)
	if err != nil {
		return "", err
	}
	path := m.ACLFile()
	if err := writeSecretFile(path, acl); err != nil {
		return "", fmt.Errorf("写入 ACL 文件失败: %w", err)
	}
	// ACL 热更新时一并刷新管理员接入信息（设备增删/转移、组别或端口变更都经此路）
	if _, err := m.WriteAdminJoinInfo(cfg); err != nil {
		logger.Logger.Warnf("写入管理员接入信息文件失败, err: %v", err)
	}
	return path, nil
}

// WriteAdminJoinInfo 把管理员接入信息渲染并写入 admin-join.txt（0600），返回文件路径。
// 核心未运行时也可写（设置/设备落库后调用），保证文件内容始终跟当前设置为准。
func (m *Manager) WriteAdminJoinInfo(cfg Config) (string, error) {
	if err := os.MkdirAll(m.runtimeDir, 0700); err != nil {
		return "", fmt.Errorf("创建 EasyTier 运行时目录失败: %w", err)
	}
	path := m.AdminJoinFile()
	if err := writeSecretFile(path, RenderAdminJoinInfo(cfg)); err != nil {
		return "", fmt.Errorf("写入管理员接入信息文件失败: %w", err)
	}
	return path, nil
}
