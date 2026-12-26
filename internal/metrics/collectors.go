package metrics

import (
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// ProxyResourceMetrics are written by the collector while others read them, so
// every field needs atomic access. The percentages hold the bits of a float64.
type ProxyResourceMetrics struct {
	GoroutineCount    uint64
	MemoryPercentBits uint64
	CPUPercentBits    uint64
}

type ProxyResourceCollector struct {
	metrics  *Metrics
	stopChan chan struct{}
	interval time.Duration
	lastCPU  cpuSample
}

func NewProxyResourceCollector(m *Metrics, interval time.Duration) *ProxyResourceCollector {
	return &ProxyResourceCollector{
		metrics:  m,
		stopChan: make(chan struct{}),
		interval: interval,
	}
}

func (prc *ProxyResourceCollector) Start() {
	// The first reading is only a baseline. The next tick reports the change.
	prc.lastCPU = readProcessCPU(time.Now())
	go func() {
		ticker := time.NewTicker(prc.interval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				prc.collect()
			case <-prc.stopChan:
				return
			}
		}
	}()
}

func (prc *ProxyResourceCollector) Stop() {
	close(prc.stopChan)
}

func (prc *ProxyResourceCollector) collect() {
	atomic.StoreUint64(&prc.metrics.Proxy.GoroutineCount, uint64(runtime.NumGoroutine()))
	StoreFloat64Bits(&prc.metrics.Proxy.CPUPercentBits, float64(prc.cpuPercent()))
	StoreFloat64Bits(&prc.metrics.Proxy.MemoryPercentBits, float64(MemoryPercent()))
}

type BackendResourceCollector struct {
	metrics  *Metrics
	stopChan chan struct{}
	interval time.Duration
	timeout  time.Duration
}

func NewBackendResourceCollector(m *Metrics, interval, timeout time.Duration) *BackendResourceCollector {
	return &BackendResourceCollector{
		metrics:  m,
		stopChan: make(chan struct{}),
		interval: interval,
		timeout:  timeout,
	}
}

func (brc *BackendResourceCollector) Start() {
	go func() {
		ticker := time.NewTicker(brc.interval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				brc.collectAll()
			case <-brc.stopChan:
				return
			}
		}
	}()
}

func (brc *BackendResourceCollector) Stop() {
	close(brc.stopChan)
}

func (brc *BackendResourceCollector) collectAll() {
	brc.metrics.Backends.Range(func(url string, bm *BackendMetrics) bool {
		go func() {
			remote, err := FetchMetrics(url+"/admin/metrics", brc.timeout)
			if err != nil {
				return
			}

			StoreFloat64Bits(
				&bm.CpuPercentBits,
				remote.CpuPercent,
			)

			StoreFloat64Bits(
				&bm.MemoryPercentBits,
				remote.MemoryPercent,
			)
		}()
		return true
	})
}

// Linux reports process CPU time in ticks of 100 Hz, including under a
// different kernel timer. See proc(5), the utime and stime fields.
const clockTicksPerSecond = 100

type cpuSample struct {
	ticks uint64
	at    time.Time
	ok    bool
}

func (prc *ProxyResourceCollector) cpuPercent() float32 {
	now := readProcessCPU(time.Now())
	prev := prc.lastCPU
	prc.lastCPU = now
	if !prev.ok || !now.ok {
		return 0
	}
	return processCPUPercent(prev.ticks, now.ticks, now.at.Sub(prev.at), runtime.NumCPU(), clockTicksPerSecond)
}

func readProcessCPU(now time.Time) cpuSample {
	data, err := os.ReadFile("/proc/self/stat")
	if err != nil {
		return cpuSample{}
	}
	ticks, ok := processCPUTicks(string(data))
	if !ok {
		return cpuSample{}
	}
	return cpuSample{ticks: ticks, at: now, ok: true}
}

// processCPUTicks reads utime+stime from /proc/self/stat. The command name
// can contain spaces, so the fields are counted after the last ")".
func processCPUTicks(stat string) (uint64, bool) {
	end := strings.LastIndex(stat, ")")
	if end < 0 || end+2 >= len(stat) {
		return 0, false
	}
	fields := strings.Fields(stat[end+2:])
	if len(fields) < 13 {
		return 0, false
	}
	utime, err1 := strconv.ParseUint(fields[11], 10, 64)
	stime, err2 := strconv.ParseUint(fields[12], 10, 64)
	if err1 != nil || err2 != nil {
		return 0, false
	}
	return utime + stime, true
}

// processCPUPercent is this process's share of the machine, from 0 to 100.
// Ticks from other processes are not an input, so their load cannot move it.
func processCPUPercent(before, after uint64, elapsed time.Duration, numCPU int, ticksPerSecond float64) float32 {
	if after < before || elapsed <= 0 || numCPU < 1 || ticksPerSecond <= 0 {
		return 0
	}
	used := float64(after-before) / ticksPerSecond
	capacity := elapsed.Seconds() * float64(numCPU)
	if capacity <= 0 {
		return 0
	}
	usage := used / capacity * 100
	if usage < 0 {
		return 0
	}
	if usage > 100 {
		return 100
	}
	return float32(usage)
}

func MemoryPercent() float32 {
	statm, err := os.ReadFile("/proc/self/statm")
	if err != nil {
		return 0
	}
	info, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0
	}
	return processMemoryPercent(string(statm), string(info), os.Getpagesize())
}

// processMemoryPercent is resident memory divided by MemTotal. MemAvailable
// describes the rest of the machine and is ignored on purpose.
func processMemoryPercent(statm, meminfo string, pageSize int) float32 {
	fields := strings.Fields(statm)
	if len(fields) < 2 || pageSize <= 0 {
		return 0
	}
	pages, err := strconv.ParseUint(fields[1], 10, 64)
	if err != nil {
		return 0
	}
	var totalKB uint64
	var found bool
	for _, line := range strings.Split(meminfo, "\n") {
		parts := strings.Fields(line)
		if len(parts) < 2 || parts[0] != "MemTotal:" {
			continue
		}
		totalKB, err = strconv.ParseUint(parts[1], 10, 64)
		if err != nil {
			return 0
		}
		found = true
		break
	}
	if !found || totalKB == 0 {
		return 0
	}
	rss := float64(pages) * float64(pageSize)
	total := float64(totalKB) * 1024
	usage := rss / total * 100
	if usage < 0 {
		return 0
	}
	if usage > 100 {
		return 100
	}
	return float32(usage)
}
