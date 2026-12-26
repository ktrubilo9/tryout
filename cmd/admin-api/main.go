// Command admin-api edits configuration over HTTP from a separate process.
// It calls the proxy's gRPC control plane and does not forward client traffic.
// ADMIN_API_TOKEN is required unless ADMIN_AUTH_ENABLED is false.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/ktrubilo9/tryout/internal/admin"
	"github.com/ktrubilo9/tryout/internal/admin/handler"
	"github.com/ktrubilo9/tryout/internal/api/adminpb"
	"github.com/ktrubilo9/tryout/internal/version"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

const shutdownTimeout = 10 * time.Second

func main() {
	if version.PrintIfRequested(os.Args[1:], os.Stdout) {
		return
	}

	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stdout, nil)))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := run(ctx); err != nil {
		slog.Error("Admin API failed", "error", err)
		os.Exit(1)
	}
}

// run returns errors instead of exiting, so that the deferred close of the
// proxy connection is always reached.
func run(ctx context.Context) error {
	proxyAddr := os.Getenv("PROXY_ADDR")
	if proxyAddr == "" {
		proxyAddr = "reverse-proxy:50051"
	}

	authEnabled := true
	if raw := os.Getenv("ADMIN_AUTH_ENABLED"); raw != "" {
		parsed, err := strconv.ParseBool(raw)
		if err != nil {
			return fmt.Errorf("invalid ADMIN_AUTH_ENABLED value: %w", err)
		}
		authEnabled = parsed
	}

	adminToken := os.Getenv("ADMIN_API_TOKEN")
	if authEnabled && adminToken == "" {
		return errors.New("ADMIN_API_TOKEN is required when admin authentication is enabled")
	}

	grpcToken := os.Getenv("ADMIN_GRPC_TOKEN")
	if grpcToken == "" {
		return errors.New("ADMIN_GRPC_TOKEN is required")
	}

	conn, err := grpc.NewClient(
		proxyAddr,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithUnaryInterceptor(admin.NewGRPCAuthClientInterceptor(grpcToken)),
	)
	if err != nil {
		return fmt.Errorf("connect to proxy admin server: %w", err)
	}
	defer func() {
		if closeErr := conn.Close(); closeErr != nil {
			slog.Warn("Failed to close proxy admin connection", "error", closeErr)
		}
	}()

	proxyClient := adminpb.NewProxyAdminClient(conn)

	mux := http.NewServeMux()

	// Backend management
	mux.HandleFunc("GET /api/backend", handler.HandleBackendsList(proxyClient))
	mux.HandleFunc("POST /api/backend", handler.HandleBackendAdd(proxyClient))
	mux.HandleFunc("GET /api/backend/{id}", handler.HandleBackendGet(proxyClient))
	mux.HandleFunc("PUT /api/backend/{id}", handler.HandleBackendUpdate(proxyClient))
	mux.HandleFunc("DELETE /api/backend/{id}", handler.HandleBackendDelete(proxyClient))

	// Virtual host management
	mux.HandleFunc("GET /api/vhost", handler.HandleVhostsList(proxyClient))
	mux.HandleFunc("POST /api/vhost", handler.HandleVhostAdd(proxyClient))
	mux.HandleFunc("GET /api/vhost/{domain}", handler.HandleVhostGet(proxyClient))
	mux.HandleFunc("PUT /api/vhost/{domain}", handler.HandleVhostUpdate(proxyClient))
	mux.HandleFunc("DELETE /api/vhost/{domain}", handler.HandleVhostDelete(proxyClient))
	mux.HandleFunc("GET /api/vhost/{domain}/security", handler.HandleSecurityConfigGet(proxyClient))
	mux.HandleFunc("PUT /api/vhost/{domain}/security", handler.HandleSecurityConfigUpdate(proxyClient))
	mux.HandleFunc("GET /api/security/policies", handler.HandlePoliciesList(proxyClient))
	mux.HandleFunc("PUT /api/security/policies/{id}", handler.HandlePolicyUpsert(proxyClient))
	mux.HandleFunc("DELETE /api/security/policies/{id}", handler.HandlePolicyDelete(proxyClient))

	// Proxy settings
	mux.HandleFunc("GET /api/config/server", handler.HandleServerConfig(proxyClient))
	mux.HandleFunc("PUT /api/config/server", handler.HandleServerConfig(proxyClient))
	mux.HandleFunc("GET /api/config/lb", handler.HandleLoadBalancerConfig(proxyClient))
	mux.HandleFunc("PUT /api/config/lb", handler.HandleLoadBalancerConfig(proxyClient))

	// Observability
	mux.HandleFunc("GET /api/decisions", handler.HandleDecisionsList(proxyClient))

	// Trials
	mux.HandleFunc("POST /api/trial", handler.HandleTrialStart(proxyClient))
	mux.HandleFunc("GET /api/trial", handler.HandleTrialGet(proxyClient))
	mux.HandleFunc("POST /api/trial/{id}/keep", handler.HandleTrialKeep(proxyClient))
	mux.HandleFunc("POST /api/trial/{id}/stop", handler.HandleTrialStop(proxyClient))

	handlerWithAuth := admin.NewAuthMiddleware(authEnabled, adminToken, mux)
	handlerWithCORS := corsMiddleware(handlerWithAuth)
	handlerWithBodyLimit := http.MaxBytesHandler(handlerWithCORS, 1<<20)

	srv := &http.Server{
		Addr:              ":8081",
		Handler:           handlerWithBodyLimit,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    64 << 10,
	}

	listener, err := net.Listen("tcp", srv.Addr)
	if err != nil {
		return err
	}
	slog.Info("Admin API started", "address", srv.Addr)
	return serve(ctx, srv, listener, shutdownTimeout)
}

// serve handles requests until ctx is canceled, then gives running requests up to
// timeout to finish.
func serve(ctx context.Context, srv *http.Server, listener net.Listener, timeout time.Duration) error {
	failed := make(chan error, 1)
	go func() {
		failed <- srv.Serve(listener)
	}()

	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}

	slog.Info("Shutting down Admin API")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		// Requests are still running. Cut them off rather than wait forever.
		_ = srv.Close()
		return fmt.Errorf("shut down: %w", err)
	}
	return nil
}

func corsMiddleware(next http.Handler) http.Handler {
	allowedOrigin := os.Getenv("ADMIN_ALLOWED_ORIGIN")
	if allowedOrigin == "" {
		allowedOrigin = "http://localhost:3000"
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Keep the default CORS target local for development, but allow overriding it without code changes.
		w.Header().Set("Access-Control-Allow-Origin", allowedOrigin)
		w.Header().Set("Access-Control-Allow-Credentials", "true")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Add("Vary", "Origin")

		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}

		next.ServeHTTP(w, r)
	})
}
