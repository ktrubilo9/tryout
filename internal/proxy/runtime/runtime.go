// Package runtime publishes the configuration, HTTP client, and load balancer
// that a request is served with.
// Handlers load one state and keep it. The next update stores a different
// state, so a request already in progress is not mixed with the new one.
package runtime

import (
	"github.com/ktrubilo9/tryout/internal/config"
	"github.com/ktrubilo9/tryout/internal/decision"
	"github.com/ktrubilo9/tryout/internal/lb"
	"github.com/ktrubilo9/tryout/internal/metrics"
	"github.com/ktrubilo9/tryout/internal/trial"
	"github.com/ktrubilo9/tryout/internal/view"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"sync/atomic"

	"time"
)

type RuntimeState struct {
	// A state is immutable after publication. Request handlers load it once so a
	// configuration update cannot mix an old router with a new HTTP client.
	Snapshot     *config.Snapshot
	HTTPClient   *http.Client
	LoadBalancer lb.LoadBalancer
	// Trial is the running or most recent trial, nil if there was none. Use
	// ActiveTrial to route requests.
	Trial *trial.Run

	backendStatuses map[string]*BackendStatus
}

// Runtime owns the published state and the backend health records.
// updateMu is held while a new state is built. Readers do not take it.
type Runtime struct {
	updateMu sync.Mutex

	Config    *config.Service
	Metrics   *metrics.Metrics
	Decisions *decision.Log
	statuses  *BackendRegistry

	state atomic.Pointer[RuntimeState]

	callbackMu                   sync.RWMutex
	onBackendHealthCheckRequired func(backend config.BackendConfig)
}

type HealthState uint8

const (
	HealthUnknown HealthState = iota
	HealthHealthy
	HealthUnhealthy
)

type BackendStatus struct {
	healthState HealthState

	consecutiveFailures uint32
	consecutiveSuccess  uint32

	lastError       string
	lastHealthCheck time.Time
	lastStateChange time.Time

	mu sync.RWMutex
}

type BackendStatusSnapshot struct {
	HealthState          HealthState
	ConsecutiveFailures  uint32
	ConsecutiveSuccesses uint32
	LastError            string
	LastHealthCheck      time.Time
	LastStateChange      time.Time
}

func (s *BackendStatus) Snapshot() BackendStatusSnapshot {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return BackendStatusSnapshot{
		HealthState:          s.healthState,
		ConsecutiveFailures:  s.consecutiveFailures,
		ConsecutiveSuccesses: s.consecutiveSuccess,
		LastError:            s.lastError,
		LastHealthCheck:      s.lastHealthCheck,
		LastStateChange:      s.lastStateChange,
	}
}

func (s *BackendStatus) IsActive() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.healthState == HealthHealthy
}

func (s *BackendStatus) ApplyProbeResult(
	healthy bool,
	probeErr error,
	htc config.HealthThresholdConfig,
	now time.Time,
) (changed bool) {
	return s.applyResult(healthy, probeErr, htc, now, true)
}

func (s *BackendStatus) ApplyPassiveResult(
	healthy bool,
	resultErr error,
	htc config.HealthThresholdConfig,
	now time.Time,
) (changed bool) {
	return s.applyResult(healthy, resultErr, htc, now, false)
}

func (s *BackendStatus) applyResult(
	healthy bool,
	resultErr error,
	htc config.HealthThresholdConfig,
	now time.Time,
	activeProbe bool,
) (changed bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	previous := s.healthState
	if activeProbe {
		s.lastHealthCheck = now
	}

	// A single probe never flips a healthy backend to unhealthy (or back again).
	// Thresholds dampen transient failures before they affect request routing.
	if healthy {
		s.consecutiveFailures = 0
		s.consecutiveSuccess++
		s.lastError = ""
		if s.consecutiveSuccess >= uint32(htc.Healthy) {
			s.healthState = HealthHealthy
		}
	} else {
		s.consecutiveSuccess = 0
		s.consecutiveFailures++
		if resultErr != nil {
			s.lastError = resultErr.Error()
		}
		if s.consecutiveFailures >= uint32(htc.Unhealthy) {
			s.healthState = HealthUnhealthy
		}
	}
	if previous != s.healthState {
		s.lastStateChange = now
		return true
	}
	return false
}

func (s *BackendStatus) Reset() {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.healthState = HealthUnknown
	s.consecutiveFailures = 0
	s.consecutiveSuccess = 0
	s.lastError = ""
	s.lastHealthCheck = time.Time{}
	s.lastStateChange = time.Time{}
}

func (s *BackendStatus) MarkHealthy() {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.healthState = HealthHealthy
	s.consecutiveFailures = 0
	s.consecutiveSuccess = 0
	s.lastError = ""
}

func NewRuntime(configPath string) (*Runtime, error) {
	cfgService, err := config.NewService(configPath)
	if err != nil {
		return nil, err
	}

	snapshot := cfgService.Snapshot()
	runtimeMetrics := metrics.NewMetrics()

	rt := &Runtime{
		Config:    cfgService,
		Metrics:   runtimeMetrics,
		Decisions: decision.NewLog(),
		statuses:  NewBackendRegistry(),
	}

	for _, b := range snapshot.Raw.Backends {
		rt.Metrics.Backends.Register(b.URL)
	}

	statuses := rt.statuses.Reconcile(snapshot.Raw.Backends)
	initial := rt.buildRuntimeState(nil, snapshot, statuses)

	rt.state.Store(initial)

	return rt, nil
}

func (state *RuntimeState) BackendStatus(id string) (*BackendStatus, bool) {
	if state == nil {
		return nil, false
	}

	status, ok := state.backendStatuses[id]
	return status, ok
}

func (state *RuntimeState) Backends() []view.BackendResponse {
	if state == nil || state.Snapshot == nil || state.Snapshot.Raw == nil {
		return nil
	}

	backends := state.Snapshot.Raw.Backends
	resp := make([]view.BackendResponse, 0, len(backends))
	for _, backend := range backends {
		if backend == nil {
			continue
		}

		item := view.BackendResponse{
			Id:      backend.Id,
			URL:     backend.URL,
			Weight:  backend.Weight,
			Enabled: backend.Enabled,
		}

		if status, ok := state.BackendStatus(backend.Id); ok {
			snap := status.Snapshot()
			item.Active = snap.HealthState == HealthHealthy
			item.ErrorCount = snap.ConsecutiveFailures
			item.LastError = snap.LastError
		}

		resp = append(resp, item)
	}

	return resp
}

func (state *RuntimeState) Backend(id string) *view.BackendResponse {
	if state == nil || state.Snapshot == nil {
		return nil
	}

	backend := state.Snapshot.BackendsById[id]
	if backend == nil {
		return nil
	}

	resp := &view.BackendResponse{
		Id:      backend.Id,
		URL:     backend.URL,
		Weight:  backend.Weight,
		Enabled: backend.Enabled,
	}
	if status, ok := state.BackendStatus(id); ok {
		snap := status.Snapshot()
		resp.Active = snap.HealthState == HealthHealthy
		resp.ErrorCount = snap.ConsecutiveFailures
		resp.LastError = snap.LastError
	}

	return resp
}

func (rt *Runtime) buildRuntimeState(previous *RuntimeState, snapshot *config.Snapshot, statuses map[string]*BackendStatus) *RuntimeState {
	var client *http.Client
	var balancer lb.LoadBalancer

	if previous != nil {
		client = previous.HTTPClient
		balancer = previous.LoadBalancer
	}

	if previous == nil ||
		previous.Snapshot == nil ||
		previous.HTTPClient == nil ||
		previous.Snapshot.Raw.Timeouts != snapshot.Raw.Timeouts {
		client = buildHTTPClient(snapshot)
	}

	if previous == nil ||
		previous.Snapshot == nil ||
		previous.LoadBalancer == nil ||
		previous.Snapshot.Raw.LoadBalancer.Strategy != snapshot.Raw.LoadBalancer.Strategy {
		balancer = lb.GetLoadBalancer(
			snapshot.Raw.LoadBalancer.Strategy,
			rt.Metrics,
		)
	}

	if !snapshot.Raw.HealthCheck.Enabled {
		for _, backend := range snapshot.Raw.Backends {
			if backend == nil || !backend.Enabled {
				continue
			}
			if status := statuses[backend.Id]; status != nil {
				status.MarkHealthy()
			}
		}
	}

	return &RuntimeState{
		Snapshot:        snapshot,
		HTTPClient:      client,
		LoadBalancer:    balancer,
		backendStatuses: statuses,
	}
}

func buildHTTPClient(snapshot *config.Snapshot) *http.Client {
	t := snapshot.Raw.Timeouts

	slog.Debug("Rebuilding HTTP client",
		"connect_timeout_ms", t.ConnectTimeoutMs,
		"response_timeout_ms", t.ResponseTimeoutMs,
		"keep_alive_timeout_ms", t.KeepAliveTimeoutMs,
		"idle_conn_timeout_ms", t.IdleConnTimeoutMs,
	)

	transport := &http.Transport{
		MaxIdleConns:        10000,
		MaxIdleConnsPerHost: 1000,
		MaxConnsPerHost:     2000,
		DisableKeepAlives:   false,
		DisableCompression:  true,
		ForceAttemptHTTP2:   true,

		IdleConnTimeout:       time.Duration(t.IdleConnTimeoutMs) * time.Millisecond,
		TLSHandshakeTimeout:   time.Duration(t.ConnectTimeoutMs) * time.Millisecond,
		ExpectContinueTimeout: time.Duration(t.ResponseTimeoutMs) * time.Millisecond,

		DialContext: (&net.Dialer{
			Timeout:   time.Duration(t.ConnectTimeoutMs) * time.Millisecond,
			KeepAlive: time.Duration(t.KeepAliveTimeoutMs) * time.Millisecond,
		}).DialContext,
	}

	// No Timeout here: it would cover the whole body and cut off long downloads.
	// The proxy handler enforces the response timeout on each wait instead.
	return &http.Client{Transport: transport}
}

func (rt *Runtime) applyUpdate(mutate func() error) error {
	rt.updateMu.Lock()
	defer rt.updateMu.Unlock()

	if err := mutate(); err != nil {
		return err
	}

	// Persist and validate before publishing. Readers either observe the complete
	// previous state or the complete next state; they never take updateMu.
	snapshot := rt.Config.Snapshot()
	previous := rt.State()

	statuses := rt.statuses.Reconcile(snapshot.Raw.Backends)
	next := rt.buildRuntimeState(previous, snapshot, statuses)
	next.Trial = previous.Trial
	endOutdatedTrial(next.Trial, previous.Snapshot, snapshot)

	rt.registerBackendMetrics(snapshot)

	published := rt.state.Swap(next)

	// Retire resources only after the new state is visible to readers.
	rt.deregisterRemovedBackendMetrics(published, next)
	closeReplacedHTTPClient(published, next)

	return nil
}

func (rt *Runtime) registerBackendMetrics(snapshot *config.Snapshot) {
	if snapshot == nil || snapshot.Raw == nil {
		return
	}

	for _, backend := range snapshot.Raw.Backends {
		if backend != nil {
			rt.Metrics.Backends.Register(backend.URL)
		}
	}
}

func (rt *Runtime) deregisterRemovedBackendMetrics(previous, next *RuntimeState) {
	if previous == nil || previous.Snapshot == nil || previous.Snapshot.Raw == nil {
		return
	}

	// Metrics are keyed by URL, so a backend that keeps its ID but moves to
	// another URL leaves metrics behind too.
	nextURLs := make(map[string]struct{})
	if next != nil && next.Snapshot != nil {
		for _, backend := range next.Snapshot.BackendsById {
			nextURLs[backend.URL] = struct{}{}
		}
	}

	for _, backend := range previous.Snapshot.Raw.Backends {
		if backend == nil {
			continue
		}
		if _, inUse := nextURLs[backend.URL]; !inUse {
			rt.Metrics.Backends.Deregister(backend.URL)
		}
	}
}

func closeReplacedHTTPClient(previous, next *RuntimeState) {
	if previous == nil || previous.HTTPClient == nil {
		return
	}
	if next != nil && previous.HTTPClient == next.HTTPClient {
		return
	}

	previous.HTTPClient.CloseIdleConnections()
}

func (rt *Runtime) State() *RuntimeState {
	return rt.state.Load()
}

func (rt *Runtime) AddBackend(backend config.BackendConfig) error {
	if err := rt.applyUpdate(func() error {
		return rt.Config.AddBackend(backend)
	}); err != nil {
		return err
	}

	if backend.Enabled {
		rt.triggerBackendHealthCheck(backend)
	}

	return nil
}

func (rt *Runtime) RemoveBackend(id string) error {
	return rt.applyUpdate(func() error {
		return rt.Config.RemoveBackend(id)
	})
}

func (rt *Runtime) UpdateBackend(id string, url string, weight int32, enabled bool) error {
	previous := rt.Config.GetBackend(id)

	if err := rt.applyUpdate(func() error {
		return rt.Config.UpdateBackend(id, url, weight, enabled)
	}); err != nil {
		return err
	}

	backend := rt.Config.GetBackend(id)
	if backend == nil {
		return nil
	}

	shouldRecheck := backend.Enabled && (previous == nil ||
		!previous.Enabled ||
		previous.URL != backend.URL)

	// The published state already has a new status for the backend, see
	// BackendRegistry.Reconcile.
	if shouldRecheck && rt.GetHealthConfig().Enabled {
		rt.triggerBackendHealthCheck(*backend)
	}

	return nil
}

func (rt *Runtime) GetBackendsResponse() []view.BackendResponse {
	return rt.State().Backends()
}

func (rt *Runtime) GetBackendResponse(id string) *view.BackendResponse {
	return rt.State().Backend(id)
}

func (rt *Runtime) UpdateServerConfig(proxyPort, adminGrpcPort int32) error {
	return rt.applyUpdate(func() error {
		return rt.Config.UpdateServer(int(proxyPort), int(adminGrpcPort))
	})
}

func (rt *Runtime) GetServerConfig() view.ServerConfigResponse {
	raw := rt.State().Snapshot.Raw
	return view.ServerConfigResponse{
		ProxyPort:     raw.Server.ProxyPort,
		AdminGrpcPort: raw.Server.AdminGrpcPort,
	}
}

func (rt *Runtime) UpdateLoadBalancerConfig(strategy string) error {
	return rt.applyUpdate(func() error {
		return rt.Config.UpdateLoadBalancer(strategy)
	})
}

func (rt *Runtime) GetLoadBalancerConfig() view.LoadBalancerConfigResponse {
	raw := rt.State().Snapshot.Raw
	return view.LoadBalancerConfigResponse{
		Strategy: raw.LoadBalancer.Strategy,
	}
}

func (rt *Runtime) GetVirtualHosts() []view.VirtualHostResponse {
	virtualHosts := rt.State().Snapshot.Raw.VirtualHosts
	resp := make([]view.VirtualHostResponse, 0, len(virtualHosts))
	for _, v := range virtualHosts {
		resp = append(resp, view.VirtualHostResponse{
			Domain:           v.Domain,
			BackendIDs:       append([]string(nil), v.BackendIDs...),
			PathRoutes:       append([]config.PathRoute(nil), v.PathRoutes...),
			SecurityPolicyID: v.SecurityPolicyID,
		})
	}
	return resp
}

func (rt *Runtime) AddVirtualHost(vhost config.VirtualHost) error {
	return rt.applyUpdate(func() error {
		return rt.Config.AddVirtualHost(vhost)
	})
}

func (rt *Runtime) RemoveVirtualHost(domain string) error {
	return rt.applyUpdate(func() error {
		return rt.Config.RemoveVirtualHost(domain)
	})
}

func (rt *Runtime) UpdateVirtualHost(domain string, vhost config.VirtualHost) error {
	return rt.applyUpdate(func() error {
		return rt.Config.UpdateVirtualHost(domain, vhost)
	})
}

func (rt *Runtime) SetOnBackendHealthCheckRequired(cb func(backend config.BackendConfig)) {
	rt.callbackMu.Lock()
	defer rt.callbackMu.Unlock()
	rt.onBackendHealthCheckRequired = cb
}

func (rt *Runtime) triggerBackendHealthCheck(backend config.BackendConfig) {
	rt.callbackMu.RLock()
	cb := rt.onBackendHealthCheckRequired
	rt.callbackMu.RUnlock()

	if cb != nil {
		cb(backend)
	}
}

func (rt *Runtime) SetVirtualHostSecurityPolicy(domain string, policyID string) error {
	return rt.applyUpdate(func() error {
		return rt.Config.SetVirtualHostSecurityPolicy(domain, policyID)
	})
}

func (rt *Runtime) RemovePolicy(id string) error {
	return rt.applyUpdate(func() error {
		return rt.Config.RemovePolicy(id)
	})
}

func (rt *Runtime) UpsertPolicy(policy config.SecurityPolicy) error {
	return rt.applyUpdate(func() error {
		return rt.Config.UpsertPolicy(policy)
	})
}

func (rt *Runtime) GetPolicies() []view.SecurityPolicyResponse {
	policies := rt.State().Snapshot.Raw.Security.Policies
	resp := make([]view.SecurityPolicyResponse, 0, len(policies))
	for _, policy := range policies {
		resp = append(resp, view.SecurityPolicyResponse{
			Id:           policy.Id,
			RateLimiting: policy.RateLimiting,
		})
	}
	return resp
}

func (rt *Runtime) GetVirtualHostSecurity(domain string) *view.VirtualHostSecurityResponse {
	snapshot := rt.State().Snapshot
	vhost := snapshot.VirtualHostForHost(domain)
	if vhost == nil {
		return nil
	}

	policy := snapshot.PoliciesById[vhost.SecurityPolicyID]
	if policy == nil {
		return nil
	}

	resp := view.VirtualHostSecurityResponse{
		Domain:           vhost.Domain,
		SecurityPolicyID: vhost.SecurityPolicyID,
		Policy: view.SecurityPolicyResponse{
			Id:           policy.Id,
			RateLimiting: policy.RateLimiting,
		},
	}
	return &resp
}

func (rt *Runtime) GetVirtualHost(host string) *view.VirtualHostResponse {
	vhost := rt.State().Snapshot.VirtualHostForHost(host)
	if vhost == nil {
		return nil
	}

	return &view.VirtualHostResponse{
		Domain:           vhost.Domain,
		BackendIDs:       append([]string(nil), vhost.BackendIDs...),
		PathRoutes:       append([]config.PathRoute(nil), vhost.PathRoutes...),
		SecurityPolicyID: vhost.SecurityPolicyID,
	}
}

// GetBackendWithStatus returns a backend and its health from the same state, so
// that a result for one URL is never recorded for another. Both are nil if the
// backend does not exist.
func (rt *Runtime) GetBackendWithStatus(id string) (*config.BackendConfig, *BackendStatus) {
	state := rt.State()
	backend := state.Snapshot.BackendsById[id]
	status, ok := state.BackendStatus(id)
	if backend == nil || !ok {
		return nil, nil
	}
	return backend, status
}

func (rt *Runtime) GetBackends() []*config.BackendConfig {
	return rt.State().Snapshot.Raw.Backends
}

func (rt *Runtime) GetHealthConfig() config.HealthCheckConfig {
	return rt.State().Snapshot.Raw.HealthCheck
}

func (rt *Runtime) GetBackendStatus(id string) (*BackendStatus, bool) {
	state := rt.State()

	status, ok := state.BackendStatus(id)
	if !ok {
		return nil, false
	}

	return status, true

}
