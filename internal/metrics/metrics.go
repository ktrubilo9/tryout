// Package metrics counts requests and keeps the latest resource sample for
// the JSON and Prometheus endpoints on the operational port.
// Handlers and collectors write the same counters, so those fields are atomic.
// One client request can record several backend attempts. A client that goes
// away is not counted as a backend failure.
package metrics

import (
	"math"
	"sync"
	"sync/atomic"
	"time"
)

// Metrics is the process-wide counters. RecordRequestEnd counts the client
// request and the backend result. RecordBackendResult counts only the attempt.
type Metrics struct {
	StartTime time.Time

	Backends *BackendMetricsManager
	Security *SecurityMetrics
	HTTP     *HTTPMetrics
	Proxy    *ProxyResourceMetrics

	TotalRequests  uint64
	FailedRequests uint64

	RequestDuration DurationHistogram
}

func NewMetrics() *Metrics {
	m := &Metrics{
		StartTime: time.Now(),
		Backends:  &BackendMetricsManager{},
		Security:  &SecurityMetrics{},
		HTTP: &HTTPMetrics{
			StatusCodes: struct {
				mu    sync.RWMutex
				items map[int]uint64
			}{items: make(map[int]uint64)},
			MethodsCount: struct {
				mu    sync.RWMutex
				items map[string]uint64
			}{items: make(map[string]uint64)},
		},
		Proxy: &ProxyResourceMetrics{},
	}

	return m
}

// RecordRequestEnd records a finished client request together with the backend
// that produced its final result.
func (m *Metrics) RecordRequestEnd(url string, latencyMs float64, isError bool, code int32) {
	m.recordRequest(isError)
	m.RecordBackendResult(url, latencyMs, isError, code)
}

// RecordRejectedRequest records a request the proxy refused without contacting a
// backend.
func (m *Metrics) RecordRejectedRequest() {
	m.recordRequest(true)
}

// RecordRequestCanceled records a request abandoned by the client. It says
// nothing about the backend, so latency and error rate stay untouched.
func (m *Metrics) RecordRequestCanceled(url string) {
	m.recordRequest(false)
	if bm := m.Backends.Get(url); bm != nil {
		atomic.AddUint64(&bm.Requests, 1)
	}
}

func (m *Metrics) recordRequest(isError bool) {
	atomic.AddUint64(&m.TotalRequests, 1)
	if isError {
		atomic.AddUint64(&m.FailedRequests, 1)
	}
}

// RecordBackendResult records one attempt against a backend without counting a
// client request. One request can make several attempts.
func (m *Metrics) RecordBackendResult(url string, latencyMs float64, isError bool, code int32) {
	if bm := m.Backends.Get(url); bm != nil {
		atomic.AddUint64(&bm.Requests, 1)
		if isError {
			atomic.AddUint64(&bm.Failures, 1)
			if code >= 500 {
				atomic.AddUint32(&bm.ConsecutiveFailures, 1)
			}
		} else {
			atomic.StoreUint32(&bm.ConsecutiveFailures, 0)
		}

		updateEWMA(&bm.LatencyEWMABits, latencyMs, 0.2, true)

		errRate := 0.0
		if isError {
			errRate = 1.0
		}
		// No errors so far is a reading too. Starting over from the first failure
		// would turn a single one into an error rate of 100%.
		updateEWMA(&bm.ErrorRateEWMABits, errRate, 0.08, false)
	}
}

func (m *Metrics) RecordRequestSize(size int64) {
	atomic.AddUint64(&m.HTTP.RequestSizeTotal, uint64(size))
}

func (m *Metrics) RecordResponseSize(size int64) {
	atomic.AddUint64(&m.HTTP.ResponseSizeTotal, uint64(size))
}

func (m *Metrics) RecordRateLimitAllow() {
	atomic.AddUint64(&m.Security.RateLimitStats.AllowedRequests, 1)
}

func (m *Metrics) RecordRateLimitBlock() {
	atomic.AddUint64(&m.Security.RateLimitStats.BlockedRequests, 1)
}

func (m *Metrics) RecordTimeout(backend string) {
	if bm := m.Backends.Get(backend); bm != nil {
		atomic.AddUint64(&bm.Timeouts, 1)
	}
}

func (m *Metrics) RecordHealthCheck(backend string, success bool) {
	if bm := m.Backends.Get(backend); bm != nil {
		atomic.AddUint64(&bm.HealthChecks, 1)
		if !success {
			atomic.AddUint64(&bm.FailedHealthChecks, 1)
		}
	}
}

func loadFloat64Bits(p *uint64) float64 {
	return math.Float64frombits(atomic.LoadUint64(p))
}

func StoreFloat64Bits(p *uint64, f float64) {
	atomic.StoreUint64(p, math.Float64bits(f))
}

// updateEWMA adds a value to a moving average. With zeroIsUnset, an average of 0
// means that there was no value yet, and the new one replaces it.
func updateEWMA(p *uint64, newVal float64, alpha float64, zeroIsUnset bool) {
	for {
		oldBits := atomic.LoadUint64(p)
		oldVal := math.Float64frombits(oldBits)

		var updated float64
		if zeroIsUnset && oldVal == 0 {
			updated = newVal
		} else {
			updated = alpha*newVal + (1.0-alpha)*oldVal
		}

		newBits := math.Float64bits(updated)
		if atomic.CompareAndSwapUint64(p, oldBits, newBits) {
			return
		}
	}
}

func (m *Metrics) GetUptime() uint64 {
	return uint64(time.Since(m.StartTime).Seconds())
}

func (m *Metrics) GetTotalRequests() uint64 {
	return atomic.LoadUint64(&m.TotalRequests)
}

func (m *Metrics) GetTotalFailedRequests() uint64 {
	return atomic.LoadUint64(&m.FailedRequests)
}

func (m *Metrics) IncrementActiveConnections(url string) {
	if bm := m.Backends.Get(url); bm != nil {
		atomic.AddUint64(&bm.ActiveConnections, 1)
	}
}

func (m *Metrics) DecrementActiveConnections(url string) {
	if bm := m.Backends.Get(url); bm != nil {
		// Use a CAS loop to avoid underflow under concurrent decrements.
		for {
			current := atomic.LoadUint64(&bm.ActiveConnections)
			if current == 0 {
				return
			}
			if atomic.CompareAndSwapUint64(&bm.ActiveConnections, current, current-1) {
				return
			}
		}
	}
}
