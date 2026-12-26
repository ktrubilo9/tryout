// Package proxy wires the process: the public HTTP server, health checks,
// metric collectors, and the gRPC control plane.
// Stopping the proxy stops those together. Choosing a backend and writing the
// response is internal/proxy/handler.
package proxy

import (
	"context"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/ktrubilo9/tryout/internal/admin/grpc"
	"github.com/ktrubilo9/tryout/internal/config"
	"github.com/ktrubilo9/tryout/internal/health"
	"github.com/ktrubilo9/tryout/internal/logger"
	"github.com/ktrubilo9/tryout/internal/metrics"
	"github.com/ktrubilo9/tryout/internal/middleware"
	"github.com/ktrubilo9/tryout/internal/proxy/runtime"

	grpcpkg "google.golang.org/grpc"
)

type Proxy struct {
	Runtime       *runtime.Runtime
	HealthManager *health.HealthManager
	ConfigPath    string
	srv           *http.Server
	opsSrv        *http.Server

	clientIPs           *middleware.ClientIPResolver
	ratelimitMiddleware *middleware.RateLimitMiddleware
	proxyCollector      *metrics.ProxyResourceCollector
	backendCollector    *metrics.BackendResourceCollector
	adminGRPCServer     *grpcpkg.Server
	adminListener       net.Listener
	opsListener         net.Listener
	stopLogging         func()
	stopOnce            sync.Once
}

func NewProxy(configPath string) *Proxy {
	if configPath == "" {
		configPath = os.Getenv("CONFIG_PATH")
	}
	if configPath == "" {
		if _, err := os.Stat("config.json"); err == nil {
			configPath = "config.json"
		} else {
			configPath = "configs/config.json"
		}
	}

	rt, err := runtime.NewRuntime(configPath)
	if err != nil {
		log.Fatal("Failed to load config: ", err)
	}

	stopLogging, err := logger.Setup(rt.Config.Snapshot().Raw.Logging, os.Stdout)
	if err != nil {
		log.Fatal("Failed to set up logging: ", err)
	}

	proxy := &Proxy{
		Runtime:     rt,
		ConfigPath:  configPath,
		stopLogging: stopLogging,
	}

	proxy.HealthManager = health.NewHealthManager(proxy.Runtime, proxy.Runtime.Metrics)

	clientIPs, err := middleware.NewClientIPResolver(os.Getenv("TRUSTED_PROXY_CIDRS"))
	if err != nil {
		log.Fatal("Failed to configure trusted proxies: ", err)
	}
	proxy.clientIPs = clientIPs
	proxy.ratelimitMiddleware = middleware.NewRateLimitMiddleware(proxy.Runtime, clientIPs)
	proxy.proxyCollector = metrics.NewProxyResourceCollector(proxy.Runtime.Metrics, 5*time.Second)
	proxy.backendCollector = metrics.NewBackendResourceCollector(proxy.Runtime.Metrics, 5*time.Second, time.Second)

	proxy.Runtime.SetOnBackendHealthCheckRequired(func(backend config.BackendConfig) {
		go proxy.HealthManager.CheckBackend(backend.Id)
	})
	return proxy
}

func (p *Proxy) Start() error {
	adminGRPCServer, adminListener, err := grpc.NewAdminGRPCServer(p.Runtime)
	if err != nil {
		return err
	}
	p.adminGRPCServer = adminGRPCServer
	p.adminListener = adminListener

	opsAddr := os.Getenv("OPS_ADDR")
	if opsAddr == "" {
		opsAddr = "127.0.0.1:9091"
	}
	opsListener, err := net.Listen("tcp", opsAddr)
	if err != nil {
		closeErr := adminListener.Close()
		adminGRPCServer.Stop()
		if closeErr != nil {
			return errors.Join(err, fmt.Errorf("close admin listener: %w", closeErr))
		}
		return err
	}
	p.opsListener = opsListener

	if err := p.HealthManager.Start(); err != nil {
		return err
	}
	p.proxyCollector.Start()
	p.backendCollector.Start()

	port := strconv.Itoa(p.Runtime.State().Snapshot.Raw.Server.ProxyPort)
	p.srv = &http.Server{
		Addr:              ":" + port,
		Handler:           p.publicHandler(),
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}

	p.opsSrv = &http.Server{
		Addr:              opsAddr,
		Handler:           p.operationalHandler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    64 << 10,
	}

	slog.Info("Proxy started",
		"port", port,
		"config_path", p.ConfigPath,
	)
	go func() {
		if serveErr := grpc.ServeAdminGRPC(p.adminGRPCServer, p.adminListener); serveErr != nil {
			slog.Error("Failed to serve admin gRPC server",
				"error", serveErr,
			)
		}
	}()
	go func() {
		slog.Info("Operational server started",
			"address", p.opsListener.Addr().String(),
		)
		if serveErr := p.opsSrv.Serve(p.opsListener); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			slog.Error("Failed to serve operational endpoints",
				"error", serveErr,
			)
		}
	}()

	err = p.srv.ListenAndServe()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func (p *Proxy) Stop(ctx context.Context) error {
	var shutdownErr error

	p.stopOnce.Do(func() {
		if p.HealthManager != nil {
			p.HealthManager.Stop()
		}
		if p.proxyCollector != nil {
			p.proxyCollector.Stop()
		}
		if p.backendCollector != nil {
			p.backendCollector.Stop()
		}
		if p.adminGRPCServer != nil {
			done := make(chan struct{})
			go func() {
				p.adminGRPCServer.GracefulStop()
				close(done)
			}()
			select {
			case <-done:
			case <-ctx.Done():
				p.adminGRPCServer.Stop()
			}
		}
		if p.srv != nil {
			shutdownErr = p.srv.Shutdown(ctx)
		}
		if p.opsSrv != nil {
			if err := p.opsSrv.Shutdown(ctx); shutdownErr == nil {
				shutdownErr = err
			}
		}
		if p.stopLogging != nil {
			p.stopLogging()
		}
	})

	return shutdownErr
}
