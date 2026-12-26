// Package lb picks a backend for one request.
// least-connections, adaptive, and random-two are the named strategies. Any
// other name is least-connections, and that substitution is logged.
package lb

import (
	"errors"
	"github.com/ktrubilo9/tryout/internal/config"
	"github.com/ktrubilo9/tryout/internal/metrics"
	"log/slog"
)

type LoadBalancer interface {
	// Next selects the next backend to rooute traffic to.
	// Returns the selected backend or an error if no backend is available.
	Next([]*config.BackendConfig) (*config.BackendConfig, error)
}

func GetLoadBalancer(strategy string, m *metrics.Metrics) LoadBalancer {
	switch strategy {
	case "least-connections":
		return NewLeastConnections(m)
	case "adaptive":
		return NewAdaptiveLB(m)
	case "random-two":
		return NewRandomTwo(m)
	default:
		slog.Warn("Unknown load balancing strategy, defaulting to least-connections",
			"strategy", strategy,
		)
		return NewLeastConnections(m)
	}
}

var ErrNoAvailableBackend = errors.New("no available backend")
