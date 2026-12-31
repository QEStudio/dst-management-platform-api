//go:build windows

package platform

import (
	"errors"
	"syscall"
	"unsafe"
)

// platformExecSelf：Windows 无法原地覆盖并替换正在运行的可执行文件，
// 自更新的守护/exec 流程在 Windows 上不可用并优雅报错（用户手动下载新版即可）。
func platformExecSelf(binary string, argv []string, env []string) error {
	return errors.New("Windows 平台不支持原地 exec 自更新，请手动下载并替换新版程序")
}

// setsidSysProcAttr：Windows 无会话概念，空属性即可。
func setsidSysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{}
}

const (
	processQueryLimitedInformation = 0x1000
	stillActive                    = 259
)

var (
	kernel32               = syscall.NewLazyDLL("kernel32.dll")
	procOpenProcess        = kernel32.NewProc("OpenProcess")
	procGetExitCodeProcess = kernel32.NewProc("GetExitCodeProcess")
	procCloseHandle        = kernel32.NewProc("CloseHandle")
)

// sysPidAlive 用 OpenProcess + GetExitCodeProcess 判断进程是否存活（标准库实现，不引入 x/sys）。
func sysPidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	h, _, _ := procOpenProcess.Call(processQueryLimitedInformation, 0, uintptr(pid))
	if h == 0 {
		return false
	}
	defer procCloseHandle.Call(h)
	var code uint32
	r1, _, _ := procGetExitCodeProcess.Call(h, uintptr(unsafe.Pointer(&code)))
	return r1 != 0 && code == stillActive
}

// isCrossDeviceErr：Windows 跨卷重命名没有 EXDEV 错误码统一形态，
// 重命名失败时一律走复制+删除兜底（兜底失败会由上层返回该错误）。
func isCrossDeviceErr(err error) bool {
	return err != nil
}
