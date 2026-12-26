package metrics

import (
	"math"
	"testing"
	"time"
)

// Fails with -race if the collector writes without synchronization.
func TestProxyResourcesCanBeReadWhileCollected(t *testing.T) {
	m := NewMetrics()
	collector := NewProxyResourceCollector(m, time.Hour)
	collected := make(chan struct{})
	go func() {
		defer close(collected)
		collector.collect()
	}()
	for {
		response := m.ToSystemMetricsResponse()
		select {
		case <-collected:
			if m.ToSystemMetricsResponse().Goroutines == 0 {
				t.Error("nothing was collected")
			}
			return
		default:
			if response.CpuPercent < 0 || response.CpuPercent > 100 {
				t.Fatalf("cpu = %v", response.CpuPercent)
			}
			time.Sleep(time.Millisecond)
		}
	}
}

func TestProcessCPUIgnoresLoadFromOtherProcesses(t *testing.T) {
	// utime and stime are fields 14 and 15, counted after the closing ")".
	// The last number is cutime. A child or another process must not move this.
	before := "1 (tryout) R 0 0 0 0 0 0 0 0 0 0 100 50 0"
	after := "1 (tryout) R 0 0 0 0 0 0 0 0 0 0 100 50 99999"
	beforeTicks, ok := processCPUTicks(before)
	if !ok {
		t.Fatal("before")
	}
	afterTicks, ok := processCPUTicks(after)
	if !ok {
		t.Fatal("after")
	}
	if got := processCPUPercent(beforeTicks, afterTicks, time.Second, 4, 100); got != 0 {
		t.Fatalf("idle process = %v, want 0", got)
	}

	// One second of this process, on a 4-CPU machine, over one second: 25%.
	// The command name contains a space, and cutime stays huge.
	busy := "1 (tryout proxy) R 0 0 0 0 0 0 0 0 0 0 200 50 99999"
	busyTicks, ok := processCPUTicks(busy)
	if !ok {
		t.Fatal("busy")
	}
	got := processCPUPercent(beforeTicks, busyTicks, time.Second, 4, 100)
	if math.Abs(float64(got-25)) > 0.01 {
		t.Fatalf("busy process = %v, want 25", got)
	}
}

func TestProcessMemoryIgnoresTheRestOfTheMachine(t *testing.T) {
	// 50 resident pages of 4096 bytes. MemAvailable says the machine is almost full.
	statm := "1000 50 10 5 0 20 0\n"
	meminfo := "MemTotal: 100000 kB\nMemFree: 500 kB\nMemAvailable: 1000 kB\nBuffers: 0 kB\nCached: 0 kB\n"
	got := processMemoryPercent(statm, meminfo, 4096)
	const want = float32(50*4096) / float32(100000*1024) * 100
	if math.Abs(float64(got-want)) > 0.001 {
		t.Fatalf("memory = %v, want %v (the machine looking full must not matter)", got, want)
	}
}

func TestProcessUsageIsZeroWhenProcIsMissing(t *testing.T) {
	if _, ok := processCPUTicks("not a stat file"); ok {
		t.Fatal("parsed a file that is not /proc/self/stat")
	}
	if got := processMemoryPercent("", "MemTotal: 1000 kB\n", 4096); got != 0 {
		t.Fatalf("empty statm = %v, want 0", got)
	}
	if got := processMemoryPercent("1000 50\n", "MemFree: 1 kB\n", 4096); got != 0 {
		t.Fatalf("missing MemTotal = %v, want 0", got)
	}
}
