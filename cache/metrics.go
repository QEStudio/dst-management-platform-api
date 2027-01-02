package cache

import "sync"

type SysMetrics struct {
	Timestamp   int64   `json:"timestamp"`
	Cpu         float64 `json:"cpu"`       // 宿主机 CPU 使用率（%）
	Memory      float64 `json:"memory"`    // 宿主机内存使用率（%）
	NetUplink   float64 `json:"netUplink"` // KB/s（当前网络命名空间，容器内即容器网络）
	NetDownlink float64 `json:"netDownlink"`
	Disk        float64 `json:"disk"` // 当前目录挂载点使用率（%）

	Load1  float64 `json:"load1"`
	Load5  float64 `json:"load5"`
	Load15 float64 `json:"load15"`
	Swap   float64 `json:"swap"` // 宿主机 Swap 使用率（%）

	DiskReadRate  float64 `json:"diskReadRate"`  // KB/s（宿主机全盘口径）
	DiskWriteRate float64 `json:"diskWriteRate"` // KB/s

	// 容器（cgroup）视角：容器内 cpu.Percent/mem.VirtualMemory 读到的是宿主机数据，
	// 面板部署在容器中时以这组为准（相对容器限额计算）
	ContainerAvailable bool    `json:"containerAvailable"`
	ContainerCpu       float64 `json:"containerCpu"`    // % of CPU limit (or of all cores when unlimited)
	CpuLimitCores      float64 `json:"cpuLimitCores"`   // 0 = 无上限
	ContainerMemory    float64 `json:"containerMemory"` // % of memory limit
	ContainerMemUsed   uint64  `json:"containerMemUsed"`
	ContainerMemLimit  uint64  `json:"containerMemLimit"` // 0 = 无上限
	ContainerSwap      float64 `json:"containerSwap"`     // % of swap limit
	ContainerSwapUsed  uint64  `json:"containerSwapUsed"`

	// 宿主机容量（字节）与逻辑核数，供监控页在当前值里展示绝对量而非仅百分比
	HostMemUsed  uint64 `json:"hostMemUsed"`
	HostMemTotal uint64 `json:"hostMemTotal"`
	HostSwapUsed  uint64 `json:"hostSwapUsed"`
	HostSwapTotal uint64 `json:"hostSwapTotal"`
	HostCpuCores  int    `json:"hostCpuCores"`
	DiskUsedBytes  uint64 `json:"diskUsed"`
	DiskTotalBytes uint64 `json:"diskTotal"`

	// 容器磁盘 IO 速率（KB/s，cgroup io 口径，与上次采样的增量平均值）
	ContainerDiskReadRate  float64 `json:"containerDiskReadRate"`
	ContainerDiskWriteRate float64 `json:"containerDiskWriteRate"`
	ContainerIOAvailable   bool    `json:"containerIOAvailable"`
}

// WorldMetricsData 世界监控数据
type WorldMetricsData struct {
	Timestamp int64   `json:"timestamp"`
	Cpu       float64 `json:"cpu"`
	Memory    float64 `json:"memory"`
	MemSize   float64 `json:"memSize"`
	Disk      int64   `json:"disk"`
}

var (
	// SystemMetrics 系统监控数据
	SystemMetrics []SysMetrics
	// SystemMetricsMutex 系统监控数据锁
	SystemMetricsMutex sync.RWMutex

	// WorldMetrics 世界监控数据，key为世界ID
	WorldMetrics = make(map[int][]WorldMetricsData)
	// WorldMetricsMutex 世界监控数据锁
	WorldMetricsMutex sync.RWMutex
)
