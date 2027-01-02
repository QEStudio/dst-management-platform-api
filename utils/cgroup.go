package utils

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/shirou/gopsutil/v4/mem"
)

// ContainerSample 一次容器（cgroup）资源快照。
// Available 为 false 表示未检测到容器环境或 cgroup 数据不可读，调用方应回退到宿主机指标。
type ContainerSample struct {
	Available        bool
	CpuPercent       float64 // 相对 CPU 上限（无上限时相对全部核心）的使用率
	CpuLimitCores    float64 // CPU 上限核数，0 表示无上限
	MemoryUsedBytes  uint64
	MemoryLimitBytes uint64  // 0 表示无上限
	MemoryPercent    float64 // 相对内存上限（无上限时相对宿主机总内存）的使用率
	SwapUsedBytes    uint64
	SwapLimitBytes   uint64 // 0 表示无上限
	SwapPercent      float64
	// 容器磁盘 IO 累计字节（cgroup io.stat / blkio），供调用方按采样间隔算速率；
	// IOAvailable 为 false 表示 io 控制器不可用（无 io.stat 或未启用）
	IOReadBytes  uint64
	IOWriteBytes uint64
	IOAvailable  bool
}

type cgroupRaw struct {
	cpuUsageUsec   uint64
	cpuQuotaCores  float64 // 0 表示无上限
	memUsedBytes   uint64
	memLimitBytes  uint64 // 0 表示无上限
	swapUsedBytes  uint64
	swapLimitBytes uint64 // 0 表示无上限
	ioReadBytes    uint64
	ioWriteBytes   uint64
	ioAvailable    bool
}

var (
	containerDetectOnce sync.Once
	containerDetected   bool

	containerStateMu   sync.Mutex
	lastCpuUsageUsec   uint64
	lastSampleTime     time.Time
	lastSampleInit     bool
	cachedHostMemTotal uint64
	hostMemTotalOnce   sync.Once
)

// IsInContainer 检测当前进程是否运行在容器中（docker/podman/lxc/k8s 等）。
// 依据：容器标记文件、cgroup 路径特征、或显式设置了有限的 cgroup 资源上限。
func IsInContainer() bool {
	containerDetectOnce.Do(func() {
		containerDetected = detectContainer()
	})
	return containerDetected
}

func detectContainer() bool {
	for _, marker := range []string{"/.dockerenv", "/run/.containerenv"} {
		if _, err := os.Stat(marker); err == nil {
			return true
		}
	}

	if data, err := os.ReadFile("/proc/self/cgroup"); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			lower := strings.ToLower(line)
			for _, hint := range []string{"docker", "kubepods", "containerd", "lxc", "podman", "libpod"} {
				if strings.Contains(lower, hint) {
					return true
				}
			}
		}
	}

	// cgroup v2 显式限额（裸机 systemd 服务很少同时把 cpu+memory 都设限并小于整机）：
	// 内存上限有限且小于宿主机总内存，即可判定为容器化运行
	if raw, ok := readCgroupV2("/sys/fs/cgroup"); ok && raw.memLimitBytes > 0 {
		if total := hostMemTotal(); total > 0 && raw.memLimitBytes < total {
			return true
		}
	}

	return false
}

// HostMemoryTotalBytes 返回宿主机物理总内存（字节），取不到时返回 0。
// 容器无内存上限时，容器使用率的默认分母。
func HostMemoryTotalBytes() uint64 {
	return hostMemTotal()
}

func hostMemTotal() uint64 {
	hostMemTotalOnce.Do(func() {
		if vm, err := mem.VirtualMemory(); err == nil {
			cachedHostMemTotal = vm.Total
		}
	})
	return cachedHostMemTotal
}

// readCgroupV2 读取 cgroup v2 根目录下当前容器的指标，root 便于测试注入。
func readCgroupV2(root string) (cgroupRaw, bool) {
	var raw cgroupRaw

	usage, ok := readUintFile(filepath.Join(root, "memory.current"))
	if !ok {
		return raw, false
	}
	raw.memUsedBytes = usage

	if v, exists := readUintOrMaxFile(filepath.Join(root, "memory.max")); exists {
		raw.memLimitBytes = v
	}
	if v, exists := readUintFile(filepath.Join(root, "memory.swap.current")); exists {
		raw.swapUsedBytes = v
	}
	if v, exists := readUintOrMaxFile(filepath.Join(root, "memory.swap.max")); exists {
		raw.swapLimitBytes = v
	}

	if data, err := os.ReadFile(filepath.Join(root, "cpu.stat")); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			fields := strings.Fields(line)
			if len(fields) == 2 && fields[0] == "usage_usec" {
				if n, err := strconv.ParseUint(fields[1], 10, 64); err == nil {
					raw.cpuUsageUsec = n
				}
			}
		}
	}

	// io.stat 每行一个设备："8:0 rbytes=.. wbytes=.. rios=.. wios=.. ..."，汇总所有设备
	if data, err := os.ReadFile(filepath.Join(root, "io.stat")); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			for _, field := range strings.Fields(line) {
				if n, err := strconv.ParseUint(strings.TrimPrefix(field, "rbytes="), 10, 64); strings.HasPrefix(field, "rbytes=") && err == nil {
					raw.ioReadBytes += n
					raw.ioAvailable = true
				} else if n, err := strconv.ParseUint(strings.TrimPrefix(field, "wbytes="), 10, 64); strings.HasPrefix(field, "wbytes=") && err == nil {
					raw.ioWriteBytes += n
					raw.ioAvailable = true
				}
			}
		}
	}

	if data, err := os.ReadFile(filepath.Join(root, "cpu.max")); err == nil {
		fields := strings.Fields(string(data))
		if len(fields) == 2 && fields[0] != "max" {
			quota, err1 := strconv.ParseFloat(fields[0], 64)
			period, err2 := strconv.ParseFloat(fields[1], 64)
			if err1 == nil && err2 == nil && period > 0 && quota > 0 {
				raw.cpuQuotaCores = quota / period
			}
		}
	}

	return raw, true
}

// readCgroupV1 读取 cgroup v1（cpuacct/memory 子目录）的指标，root 为 /sys/fs/cgroup，便于测试。
func readCgroupV1(root string) (cgroupRaw, bool) {
	var raw cgroupRaw

	used, ok := readUintFile(filepath.Join(root, "memory", "memory.usage_in_bytes"))
	if !ok {
		return raw, false
	}
	raw.memUsedBytes = used

	// v1 无上限时 limit 为页对齐的超大值（约 LLONG_MAX），以宿主机总内存为界判定
	if v, exists := readUintFile(filepath.Join(root, "memory", "memory.limit_in_bytes")); exists {
		if total := hostMemTotal(); total == 0 || v < total {
			raw.memLimitBytes = v
		}
	}
	if v, exists := readUintFile(filepath.Join(root, "memory", "memory.memsw.usage_in_bytes")); exists && raw.memUsedBytes <= v {
		raw.swapUsedBytes = v - raw.memUsedBytes
	}
	if v, exists := readUintFile(filepath.Join(root, "memory", "memory.memsw.limit_in_bytes")); exists && raw.memLimitBytes > 0 && v > raw.memLimitBytes {
		raw.swapLimitBytes = v - raw.memLimitBytes
	}

	if v, exists := readUintFile(filepath.Join(root, "cpuacct", "cpuacct.usage")); exists {
		raw.cpuUsageUsec = v / 1000 // 纳秒转微秒，与 v2 usage_usec 对齐
	}

	// blkio v1：blkio.throttle.io_service_bytes 每行 "MAJ:MIN Read|Write|Total 字节数"
	if data, err := os.ReadFile(filepath.Join(root, "blkio", "blkio.throttle.io_service_bytes")); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			fields := strings.Fields(line)
			if len(fields) != 3 {
				continue
			}
			n, err := strconv.ParseUint(fields[2], 10, 64)
			if err != nil {
				continue
			}
			switch fields[1] {
			case "Read":
				raw.ioReadBytes += n
				raw.ioAvailable = true
			case "Write":
				raw.ioWriteBytes += n
				raw.ioAvailable = true
			}
		}
	}

	quota, qok := readIntFile(filepath.Join(root, "cpu", "cpu.cfs_quota_us"))
	period, pok := readIntFile(filepath.Join(root, "cpu", "cpu.cfs_period_us"))
	if qok && pok && quota > 0 && period > 0 {
		raw.cpuQuotaCores = float64(quota) / float64(period)
	}

	return raw, true
}

func readUintFile(path string) (uint64, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	n, err := strconv.ParseUint(strings.TrimSpace(string(data)), 10, 64)
	return n, err == nil
}

// readUintOrMaxFile 读取 v2 的上限文件："max" 表示无上限（返回 0, true），正常数值返回其值。
func readUintOrMaxFile(path string) (uint64, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	s := strings.TrimSpace(string(data))
	if s == "max" {
		return 0, true
	}
	n, err := strconv.ParseUint(s, 10, 64)
	return n, err == nil
}

func readIntFile(path string) (int64, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	n, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
	return n, err == nil
}

// cpuPercentBetween 计算两次 cpu.stat usage_usec 采样间的 CPU 使用率（相对 denomCores）。
func cpuPercentBetween(prevUsec, curUsec uint64, prevTime, curTime time.Time, denomCores float64) float64 {
	if curUsec <= prevUsec || !curTime.After(prevTime) || denomCores <= 0 {
		return 0
	}
	usedSec := float64(curUsec-prevUsec) / 1e6
	wallSec := curTime.Sub(prevTime).Seconds()
	if wallSec <= 0 {
		return 0
	}
	return usedSec / wallSec / denomCores * 100
}

func percentOf(part, total uint64) float64 {
	if total == 0 {
		return 0
	}
	return float64(part) / float64(total) * 100
}

var (
	containerIOMu   sync.Mutex
	lastIOReadBytes uint64
	lastIOWriteBytes uint64
	lastIOTime      time.Time
	lastIOInit      bool
)

// ContainerDiskIOStatus 由相邻两次容器采样推导磁盘读写速率（KB/s）。
// 容器 IO 不可用（未在容器中或 io 控制器未启用）时 ok 为 false，调用方回退宿主机口径。
func ContainerDiskIOStatus(sample ContainerSample) (readKBps, writeKBps float64, ok bool) {
	if !sample.Available || !sample.IOAvailable {
		return 0, 0, false
	}
	now := time.Now()
	containerIOMu.Lock()
	defer containerIOMu.Unlock()
	if lastIOInit && now.After(lastIOTime) && sample.IOReadBytes >= lastIOReadBytes && sample.IOWriteBytes >= lastIOWriteBytes {
		if windowSec := now.Sub(lastIOTime).Seconds(); windowSec > 0 {
			readKBps = float64(sample.IOReadBytes-lastIOReadBytes) / 1024 / windowSec
			writeKBps = float64(sample.IOWriteBytes-lastIOWriteBytes) / 1024 / windowSec
		}
	}
	lastIOReadBytes = sample.IOReadBytes
	lastIOWriteBytes = sample.IOWriteBytes
	lastIOTime = now
	lastIOInit = true
	return readKBps, writeKBps, true
}

// ContainerSampleNow 采集当前容器的一次资源快照（含相对上次调用的 CPU 使用率）。
// 未在容器中或 cgroup 不可读时 Available 为 false。
func ContainerSampleNow() ContainerSample {
	if !IsInContainer() {
		return ContainerSample{}
	}

	raw, ok := readCgroupV2("/sys/fs/cgroup")
	if !ok {
		raw, ok = readCgroupV1("/sys/fs/cgroup")
	}
	if !ok {
		return ContainerSample{}
	}

	sample := ContainerSample{
		Available:        true,
		CpuLimitCores:    raw.cpuQuotaCores,
		MemoryUsedBytes:  raw.memUsedBytes,
		MemoryLimitBytes: raw.memLimitBytes,
		SwapUsedBytes:    raw.swapUsedBytes,
		SwapLimitBytes:   raw.swapLimitBytes,
		IOReadBytes:      raw.ioReadBytes,
		IOWriteBytes:     raw.ioWriteBytes,
		IOAvailable:      raw.ioAvailable,
	}

	denom := raw.cpuQuotaCores
	if denom <= 0 {
		denom = float64(runtime.NumCPU())
	}

	now := time.Now()
	containerStateMu.Lock()
	if lastSampleInit {
		sample.CpuPercent = cpuPercentBetween(lastCpuUsageUsec, raw.cpuUsageUsec, lastSampleTime, now, denom)
	}
	lastCpuUsageUsec = raw.cpuUsageUsec
	lastSampleTime = now
	lastSampleInit = true
	containerStateMu.Unlock()

	memDenom := raw.memLimitBytes
	if memDenom == 0 {
		memDenom = hostMemTotal()
	}
	sample.MemoryPercent = percentOf(raw.memUsedBytes, memDenom)
	sample.SwapPercent = percentOf(raw.swapUsedBytes, raw.swapLimitBytes)

	return sample
}
