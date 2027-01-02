package utils

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeCgroupFile(t *testing.T, root, rel, content string) {
	t.Helper()
	path := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestReadCgroupV2Limited(t *testing.T) {
	root := t.TempDir()
	writeCgroupFile(t, root, "memory.current", "536870912\n")
	writeCgroupFile(t, root, "memory.max", "1073741824\n")
	writeCgroupFile(t, root, "memory.swap.current", "1048576\n")
	writeCgroupFile(t, root, "memory.swap.max", "2097152\n")
	writeCgroupFile(t, root, "cpu.stat", "usage_usec 5000000\nuser_usec 4000000\n")
	writeCgroupFile(t, root, "cpu.max", "200000 100000\n")

	raw, ok := readCgroupV2(root)
	if !ok {
		t.Fatal("expected ok")
	}
	if raw.memUsedBytes != 536870912 || raw.memLimitBytes != 1073741824 {
		t.Fatalf("mem = %d/%d, want 536870912/1073741824", raw.memUsedBytes, raw.memLimitBytes)
	}
	if raw.swapUsedBytes != 1048576 || raw.swapLimitBytes != 2097152 {
		t.Fatalf("swap = %d/%d, want 1048576/2097152", raw.swapUsedBytes, raw.swapLimitBytes)
	}
	if raw.cpuUsageUsec != 5000000 {
		t.Fatalf("cpuUsage = %d, want 5000000", raw.cpuUsageUsec)
	}
	if raw.cpuQuotaCores != 2 {
		t.Fatalf("quota cores = %v, want 2", raw.cpuQuotaCores)
	}
}

func TestReadCgroupV2Unlimited(t *testing.T) {
	root := t.TempDir()
	writeCgroupFile(t, root, "memory.current", "1024\n")
	writeCgroupFile(t, root, "memory.max", "max\n")
	writeCgroupFile(t, root, "cpu.max", "max 100000\n")

	raw, ok := readCgroupV2(root)
	if !ok {
		t.Fatal("expected ok")
	}
	if raw.memLimitBytes != 0 {
		t.Fatalf("memLimit = %d, want 0 (unlimited)", raw.memLimitBytes)
	}
	if raw.cpuQuotaCores != 0 {
		t.Fatalf("quota cores = %v, want 0 (unlimited)", raw.cpuQuotaCores)
	}
}

func TestReadCgroupV2Missing(t *testing.T) {
	if _, ok := readCgroupV2(t.TempDir()); ok {
		t.Fatal("expected not ok for empty dir")
	}
}

func TestReadCgroupV1(t *testing.T) {
	root := t.TempDir()
	writeCgroupFile(t, root, "memory/memory.usage_in_bytes", "268435456\n")
	writeCgroupFile(t, root, "memory/memory.limit_in_bytes", "1073741824\n")
	writeCgroupFile(t, root, "memory/memory.memsw.usage_in_bytes", "301989888\n")
	writeCgroupFile(t, root, "memory/memory.memsw.limit_in_bytes", "1610612736\n")
	writeCgroupFile(t, root, "cpuacct/cpuacct.usage", "3000000000\n") // ns -> 3000000 usec
	writeCgroupFile(t, root, "cpu/cpu.cfs_quota_us", "150000\n")
	writeCgroupFile(t, root, "cpu/cpu.cfs_period_us", "100000\n")

	raw, ok := readCgroupV1(root)
	if !ok {
		t.Fatal("expected ok")
	}
	if raw.memUsedBytes != 268435456 || raw.memLimitBytes != 1073741824 {
		t.Fatalf("mem = %d/%d, want 268435456/1073741824", raw.memUsedBytes, raw.memLimitBytes)
	}
	if raw.swapUsedBytes != 33554432 || raw.swapLimitBytes != 536870912 {
		t.Fatalf("swap = %d/%d, want 33554432/536870912", raw.swapUsedBytes, raw.swapLimitBytes)
	}
	if raw.cpuUsageUsec != 3000000 {
		t.Fatalf("cpuUsage = %d, want 3000000", raw.cpuUsageUsec)
	}
	if raw.cpuQuotaCores != 1.5 {
		t.Fatalf("quota cores = %v, want 1.5", raw.cpuQuotaCores)
	}
}

func TestCpuPercentBetween(t *testing.T) {
	t0 := time.Unix(1000, 0)
	// 2 秒内用了 1 秒 CPU，在 2 核上限下 = 25%
	got := cpuPercentBetween(0, 1_000_000, t0, t0.Add(2*time.Second), 2)
	if got != 25 {
		t.Fatalf("percent = %v, want 25", got)
	}
	// 无增量 / 时间不前进 -> 0
	if got := cpuPercentBetween(100, 100, t0, t0.Add(time.Second), 2); got != 0 {
		t.Fatalf("zero-delta percent = %v, want 0", got)
	}
	if got := cpuPercentBetween(0, 100, t0, t0, 2); got != 0 {
		t.Fatalf("zero-window percent = %v, want 0", got)
	}
}

func TestPercentOf(t *testing.T) {
	if got := percentOf(50, 200); got != 25 {
		t.Fatalf("percentOf(50,200) = %v, want 25", got)
	}
	if got := percentOf(1, 0); got != 0 {
		t.Fatalf("percentOf(1,0) = %v, want 0", got)
	}
}
