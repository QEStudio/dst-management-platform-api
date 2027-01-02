package scheduler

import "testing"

func TestSetSysMetricsIntervalClamp(t *testing.T) {
	cases := []struct {
		in   int
		want int
	}{
		{0, DefaultSysMetricsInterval},
		{-5, DefaultSysMetricsInterval},
		{1, 2},
		{2, 2},
		{10, 10},
		{300, 300},
		{9999, 300},
	}
	for _, c := range cases {
		if got := SetSysMetricsInterval(c.in); got != c.want {
			t.Fatalf("SetSysMetricsInterval(%d) = %d, want %d", c.in, got, c.want)
		}
		if got := CurrentSysMetricsInterval(); got != c.want {
			t.Fatalf("CurrentSysMetricsInterval() = %d, want %d", got, c.want)
		}
	}
	// 复位，避免影响其它测试的默认值假设
	SetSysMetricsInterval(DefaultSysMetricsInterval)
}
