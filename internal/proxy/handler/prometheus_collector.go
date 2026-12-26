package handler

import (
	"strconv"
	"time"

	"github.com/ktrubilo9/tryout/internal/proxy/runtime"
	"github.com/ktrubilo9/tryout/internal/trial"
	"github.com/prometheus/client_golang/prometheus"
)

type proxyCollector struct {
	rt *runtime.Runtime

	goroutinesDesc            *prometheus.Desc
	memoryPercentDesc         *prometheus.Desc
	cpuPercentDesc            *prometheus.Desc
	uptimeSecondsDesc         *prometheus.Desc
	requestsTotalDesc         *prometheus.Desc
	failedRequestsTotalDesc   *prometheus.Desc
	requestDurationDesc       *prometheus.Desc
	rateLimitAllowedTotalDesc *prometheus.Desc
	rateLimitBlockedTotalDesc *prometheus.Desc
	requestSizeBytesDesc      *prometheus.Desc
	responseSizeBytesDesc     *prometheus.Desc
	httpStatusTotalDesc       *prometheus.Desc
	httpMethodTotalDesc       *prometheus.Desc
	backendRequestsTotalDesc  *prometheus.Desc
	backendFailuresTotalDesc  *prometheus.Desc
	backendTimeoutsTotalDesc  *prometheus.Desc
	backendActiveConnsDesc    *prometheus.Desc
	backendLatencyEWMADesc    *prometheus.Desc
	backendErrorRateEWMADesc  *prometheus.Desc
	trialRunningDesc          *prometheus.Desc
	trialRequestsTotalDesc    *prometheus.Desc
	trialErrorsTotalDesc      *prometheus.Desc
}

func newProxyCollector(rt *runtime.Runtime) *proxyCollector {
	return &proxyCollector{
		rt:             rt,
		goroutinesDesc: prometheus.NewDesc("reverse_proxy_goroutines", "Number of goroutines", nil, nil),
		memoryPercentDesc: prometheus.NewDesc(
			"reverse_proxy_memory_percent",
			"Resident memory of this process, as a percent of the machine",
			nil, nil,
		),
		cpuPercentDesc: prometheus.NewDesc(
			"reverse_proxy_cpu_percent",
			"CPU time of this process, as a percent of the machine",
			nil, nil,
		),
		uptimeSecondsDesc:       prometheus.NewDesc("reverse_proxy_uptime_seconds", "Proxy uptime", nil, nil),
		requestsTotalDesc:       prometheus.NewDesc("reverse_proxy_requests_total", "Total requests", nil, nil),
		failedRequestsTotalDesc: prometheus.NewDesc("reverse_proxy_failed_requests_total", "Total failed requests", nil, nil),
		requestDurationDesc: prometheus.NewDesc(
			"reverse_proxy_request_duration_seconds",
			"Time from the arrival of a request to the end of its response",
			nil,
			nil,
		),
		rateLimitAllowedTotalDesc: prometheus.NewDesc(
			"reverse_proxy_rate_limit_allowed_total",
			"Requests allowed by rate limiter",
			nil,
			nil,
		),
		rateLimitBlockedTotalDesc: prometheus.NewDesc(
			"reverse_proxy_rate_limit_blocked_total",
			"Requests blocked by rate limiter",
			nil,
			nil,
		),
		requestSizeBytesDesc:     prometheus.NewDesc("reverse_proxy_request_size_bytes", "Total request size", nil, nil),
		responseSizeBytesDesc:    prometheus.NewDesc("reverse_proxy_response_size_bytes", "Total response size", nil, nil),
		httpStatusTotalDesc:      prometheus.NewDesc("reverse_proxy_http_status_total", "HTTP status codes", []string{"code"}, nil),
		httpMethodTotalDesc:      prometheus.NewDesc("reverse_proxy_http_method_total", "HTTP methods", []string{"method"}, nil),
		backendRequestsTotalDesc: prometheus.NewDesc("reverse_proxy_backend_requests_total", "Backend requests", []string{"backend"}, nil),
		backendFailuresTotalDesc: prometheus.NewDesc("reverse_proxy_backend_failures_total", "Backend failures", []string{"backend"}, nil),
		backendTimeoutsTotalDesc: prometheus.NewDesc("reverse_proxy_backend_timeouts_total", "Backend timeouts", []string{"backend"}, nil),
		backendActiveConnsDesc:   prometheus.NewDesc("reverse_proxy_backend_active_connections", "Backend active connections", []string{"backend"}, nil),
		backendLatencyEWMADesc:   prometheus.NewDesc("reverse_proxy_backend_latency_ewma", "Backend latency EWMA", []string{"backend"}, nil),
		backendErrorRateEWMADesc: prometheus.NewDesc("reverse_proxy_backend_error_rate_ewma", "Backend error rate EWMA", []string{"backend"}, nil),
		trialRunningDesc:         prometheus.NewDesc("reverse_proxy_trial_running", "Whether a trial is running", nil, nil),
		trialRequestsTotalDesc: prometheus.NewDesc(
			"reverse_proxy_trial_requests_total",
			"Requests of the current or last trial, without those given up by the client",
			[]string{"side"},
			nil,
		),
		trialErrorsTotalDesc: prometheus.NewDesc(
			"reverse_proxy_trial_errors_total",
			"Failed requests of the current or last trial",
			[]string{"side", "kind"},
			nil,
		),
	}
}

func (c *proxyCollector) Describe(ch chan<- *prometheus.Desc) {
	descs := []*prometheus.Desc{
		c.goroutinesDesc,
		c.memoryPercentDesc,
		c.cpuPercentDesc,
		c.uptimeSecondsDesc,
		c.requestsTotalDesc,
		c.failedRequestsTotalDesc,
		c.requestDurationDesc,
		c.rateLimitAllowedTotalDesc,
		c.rateLimitBlockedTotalDesc,
		c.requestSizeBytesDesc,
		c.responseSizeBytesDesc,
		c.httpStatusTotalDesc,
		c.httpMethodTotalDesc,
		c.backendRequestsTotalDesc,
		c.backendFailuresTotalDesc,
		c.backendTimeoutsTotalDesc,
		c.backendActiveConnsDesc,
		c.backendLatencyEWMADesc,
		c.backendErrorRateEWMADesc,
		c.trialRunningDesc,
		c.trialRequestsTotalDesc,
		c.trialErrorsTotalDesc,
	}
	for _, desc := range descs {
		ch <- desc
	}
}

func (c *proxyCollector) Collect(ch chan<- prometheus.Metric) {
	sys := c.rt.Metrics.ToSystemMetricsResponse()
	backends := c.rt.Metrics.ToAllBackendsResponse()
	rateLimit := c.rt.Metrics.ToSecurityMetricsResponse()
	httpMetrics := c.rt.Metrics.ToHTTPMetricsResponse()

	ch <- prometheus.MustNewConstMetric(c.goroutinesDesc, prometheus.GaugeValue, float64(sys.Goroutines))
	ch <- prometheus.MustNewConstMetric(c.memoryPercentDesc, prometheus.GaugeValue, float64(sys.MemoryPercent))
	ch <- prometheus.MustNewConstMetric(c.cpuPercentDesc, prometheus.GaugeValue, float64(sys.CpuPercent))
	ch <- prometheus.MustNewConstMetric(c.uptimeSecondsDesc, prometheus.CounterValue, float64(c.rt.Metrics.GetUptime()))
	ch <- prometheus.MustNewConstMetric(c.requestsTotalDesc, prometheus.CounterValue, float64(c.rt.Metrics.GetTotalRequests()))
	ch <- prometheus.MustNewConstMetric(c.failedRequestsTotalDesc, prometheus.CounterValue, float64(c.rt.Metrics.GetTotalFailedRequests()))
	count, sum, buckets := c.rt.Metrics.RequestDuration.Snapshot()
	ch <- prometheus.MustNewConstHistogram(c.requestDurationDesc, count, sum, buckets)
	ch <- prometheus.MustNewConstMetric(c.rateLimitAllowedTotalDesc, prometheus.CounterValue, float64(rateLimit.AllowedRequests))
	ch <- prometheus.MustNewConstMetric(c.rateLimitBlockedTotalDesc, prometheus.CounterValue, float64(rateLimit.BlockedRequests))
	ch <- prometheus.MustNewConstMetric(c.requestSizeBytesDesc, prometheus.CounterValue, float64(httpMetrics.TotalRequestSize))
	ch <- prometheus.MustNewConstMetric(c.responseSizeBytesDesc, prometheus.CounterValue, float64(httpMetrics.TotalResponseSize))

	for code, count := range httpMetrics.StatusCodes {
		ch <- prometheus.MustNewConstMetric(c.httpStatusTotalDesc, prometheus.CounterValue, float64(count), strconv.Itoa(int(code)))
	}
	for method, count := range httpMetrics.MethodsCount {
		ch <- prometheus.MustNewConstMetric(c.httpMethodTotalDesc, prometheus.CounterValue, float64(count), method)
	}
	for _, backend := range backends.Backends {
		ch <- prometheus.MustNewConstMetric(c.backendRequestsTotalDesc, prometheus.CounterValue, float64(backend.Requests), backend.URL)
		ch <- prometheus.MustNewConstMetric(c.backendFailuresTotalDesc, prometheus.CounterValue, float64(backend.Failures), backend.URL)
		ch <- prometheus.MustNewConstMetric(c.backendTimeoutsTotalDesc, prometheus.CounterValue, float64(backend.Timeouts), backend.URL)
		ch <- prometheus.MustNewConstMetric(c.backendActiveConnsDesc, prometheus.GaugeValue, float64(backend.ActiveConnections), backend.URL)
		ch <- prometheus.MustNewConstMetric(c.backendLatencyEWMADesc, prometheus.GaugeValue, backend.LatencyEWMA, backend.URL)
		ch <- prometheus.MustNewConstMetric(c.backendErrorRateEWMADesc, prometheus.GaugeValue, backend.ErrorRateEWMA, backend.URL)
	}
	c.collectTrial(ch)
}

// collectTrial leaves the trial ID out: as a label it would add new series for
// every trial. The counters of a new trial start at zero, which Prometheus handles
// like a restart. They stay after the end, as late requests may still be counted.
func (c *proxyCollector) collectTrial(ch chan<- prometheus.Metric) {
	state := c.rt.State()
	running := 0.0
	if state.ActiveTrial(time.Now()) != nil {
		running = 1
	}
	ch <- prometheus.MustNewConstMetric(c.trialRunningDesc, prometheus.GaugeValue, running)
	if state.Trial == nil {
		return
	}

	results := state.Trial.Results()
	for side, result := range map[trial.Side]trial.SideResult{trial.Current: results.Current, trial.Trial: results.Trial} {
		judged := result.Requests - result.ClientsGone
		ch <- prometheus.MustNewConstMetric(c.trialRequestsTotalDesc, prometheus.CounterValue, float64(judged), side.String())
		for kind, count := range map[string]uint64{
			"server_error": result.Errors.ServerError,
			"timed_out":    result.Errors.TimedOut,
			"failed":       result.Errors.Failed,
			"broken_off":   result.Errors.BrokenOff,
			"no_backend":   result.Errors.NoBackend,
		} {
			ch <- prometheus.MustNewConstMetric(c.trialErrorsTotalDesc, prometheus.CounterValue, float64(count), side.String(), kind)
		}
	}
}
