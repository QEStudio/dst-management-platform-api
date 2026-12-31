//go:build !windows

package platform

import (
	"errors"
	"syscall"
)

// platformExecSelf 用新镜像原地替换当前进程（仅 Unix 可行）。
func platformExecSelf(binary string, argv []string, env []string) error {
	return syscall.Exec(binary, argv, env)
}

// setsidSysProcAttr 让子进程独立成会话：父进程退出/被 exec 后守护不受终端与进程组影响。
func setsidSysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setsid: true}
}

// sysPidAlive 以 0 号信号探测进程是否存在。
func sysPidAlive(pid int) bool {
	return syscall.Kill(pid, 0) == nil
}

// isCrossDeviceErr 判断重命名失败是否为跨文件系统（EXDEV，需退化为复制+删除）。
func isCrossDeviceErr(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, syscall.EXDEV)
}
