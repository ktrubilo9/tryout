// Package health decides which backends should receive traffic.
// Probes use their own HTTP client, so a slow health check does not occupy the
// connections that serve client requests.
package health

import (
	"context"
	"errors"
	"github.com/ktrubilo9/tryout/internal/config"
	"github.com/ktrubilo9/tryout/internal/metrics"
	"github.com/ktrubilo9/tryout/internal/proxy/runtime"
	"log/slog"
	"sync"
	"time"
)

var ErrHealthManagerRunning = errors.New("health manager is already running")

// HealthManager runs the probe schedule.
// Start returns ErrHealthManagerRunning if the manager is already running.
// After Stop, it can be started again.
// When health checks are disabled, Start returns nil and does not probe.
type HealthManager struct {
	runtime HealthRuntime
	metrics *metrics.Metrics

	mu sync.RWMutex

	workers WorkerPool
	prober  *HTTPProber
	cancel  context.CancelFunc

	started bool
}

func NewHealthManager(runtime HealthRuntime, metrics *metrics.Metrics) *HealthManager {
	return &HealthManager{
		runtime: runtime,
		metrics: metrics,
	}
}

func (hm *HealthManager) Start() error {
	hm.mu.Lock()
	if hm.started {
		hm.mu.Unlock()
		return ErrHealthManagerRunning
	}

	cfg := hm.runtime.GetHealthConfig()
	hm.started = true
	if !cfg.Enabled {
		hm.mu.Unlock()
		slog.Info("Health manager is disabled")
		return nil
	}

	ctx, cancel, scheduler, workers, prober := hm.buildComponents(cfg)
	workers.Start()
	hm.cancel = cancel
	hm.prober = prober
	hm.workers = workers
	hm.mu.Unlock()

	slog.Info("Health manager started",
		"interval_ms", cfg.Schedule.IntervalMs,
		"timeout_ms", cfg.Probe.TimeoutMs,
		"healthy_threshold", cfg.Thresholds.Healthy,
		"unhealthy_threshold", cfg.Thresholds.Unhealthy,
		"path", cfg.Probe.Path,
	)

	go hm.runLoop(ctx, scheduler, workers, cfg)

	return nil
}

func (hm *HealthManager) Stop() {
	hm.mu.Lock()

	if !hm.started {
		hm.mu.Unlock()
		return
	}

	cancel := hm.cancel
	workers := hm.workers
	prober := hm.prober

	hm.started = false
	hm.cancel = nil
	hm.workers = nil
	hm.prober = nil

	hm.mu.Unlock()

	if cancel != nil {
		cancel()
	}

	if workers != nil {
		workers.Stop()
	}
	if prober != nil {
		prober.CloseIdleConnections()
	}

	slog.Info("Health manager stopped")
}

// Main health checking loop
func (hm *HealthManager) runLoop(
	ctx context.Context,
	scheduler *Scheduler,
	workers WorkerPool,
	cfg config.HealthCheckConfig,
) {
	for {
		backends := hm.runtime.GetBackends()
		now := time.Now()
		for _, backend := range backends {
			if backend == nil || !backend.Enabled {
				continue
			}
			status, ok := hm.runtime.GetBackendStatus(backend.Id)
			if !ok || !shouldScheduleProbe(status.Snapshot(), cfg, now) {
				continue
			}

			if !workers.Submit(HealthCheckJob{
				BackendID: backend.Id,
			}) {
				slog.Debug("Health check was already pending or the queue was full",
					"backend_id", backend.Id,
				)
			}
		}

		if err := scheduler.Wait(ctx); err != nil {
			return
		}
	}
}

// CheckBackend checks a new or changed backend without waiting for the schedule.
// If a check of its earlier settings is still running, the new one follows it.
func (hm *HealthManager) CheckBackend(backendID string) {
	hm.mu.RLock()

	if !hm.started || hm.workers == nil {
		hm.mu.RUnlock()
		return
	}

	workers := hm.workers
	hm.mu.RUnlock()

	_ = workers.Submit(HealthCheckJob{BackendID: backendID, Recheck: true})
}

// processJob processes a single health check job.
func (hm *HealthManager) processJob(
	ctx context.Context,
	job HealthCheckJob,
	cfg config.HealthCheckConfig,
	prober *HTTPProber,
) {
	backend, status := hm.runtime.GetBackendWithStatus(job.BackendID)
	if backend == nil || !backend.Enabled {
		return
	}

	if !cfg.Enabled {
		return
	}

	result := prober.Probe(
		ctx,
		backend,
		cfg.Probe,
	)

	if hm.metrics != nil {
		hm.metrics.RecordHealthCheck(
			backend.URL,
			result.Healthy,
		)
	}

	changed := status.ApplyProbeResult(result.Healthy, result.Err, cfg.Thresholds, time.Now())

	if changed {
		snap := status.Snapshot()
		slog.Info("Backend status changed",
			"backend", backend.URL,
			"status", logStatus(snap.HealthState),
			"last_err", snap.LastError,
		)
	}
}

func (hm *HealthManager) buildComponents(cfg config.HealthCheckConfig) (
	context.Context,
	context.CancelFunc,
	*Scheduler,
	WorkerPool,
	*HTTPProber,
) {
	ctx, cancel := context.WithCancel(context.Background())
	scheduler := NewScheduler(
		time.Duration(cfg.Schedule.IntervalMs)*time.Millisecond,
		time.Duration(cfg.Schedule.JitterMs)*time.Millisecond,
	)
	prober := NewConfiguredHTTPProber(cfg.Transport)
	workers := NewBoundedWorkerPool(
		ctx,
		cfg.Concurrency.Workers,
		cfg.Concurrency.QueueSize,
		func(workerCtx context.Context, job HealthCheckJob) {
			hm.processJob(workerCtx, job, cfg, prober)
		},
	)
	return ctx, cancel, scheduler, workers, prober
}

func shouldScheduleProbe(
	status runtime.BackendStatusSnapshot,
	cfg config.HealthCheckConfig,
	now time.Time,
) bool {
	if !cfg.Recovery.Backoff.Enabled || status.HealthState != runtime.HealthUnhealthy {
		return true
	}
	if status.LastHealthCheck.IsZero() {
		return true
	}
	return !now.Before(status.LastHealthCheck.Add(recoveryBackoff(status, cfg)))
}

func recoveryBackoff(
	status runtime.BackendStatusSnapshot,
	cfg config.HealthCheckConfig,
) time.Duration {
	backoff := cfg.Recovery.Backoff
	delay := time.Duration(backoff.InitialMs) * time.Millisecond
	maximum := time.Duration(backoff.MaxMs) * time.Millisecond

	failuresAfterEjection := uint32(0)
	threshold := uint32(cfg.Thresholds.Unhealthy)
	if status.ConsecutiveFailures > threshold {
		failuresAfterEjection = status.ConsecutiveFailures - threshold
	}
	for range failuresAfterEjection {
		next := time.Duration(float64(delay) * backoff.Multiplier)
		if next >= maximum || next <= delay {
			return maximum
		}
		delay = next
	}
	if delay > maximum {
		return maximum
	}
	return delay
}

func logStatus(hs runtime.HealthState) string {
	switch hs {
	case runtime.HealthHealthy:
		return "healthy"
	case runtime.HealthUnhealthy:
		return "unhealthy"
	default:
		return "unknown"
	}
}
