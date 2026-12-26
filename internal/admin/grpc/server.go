// Package grpc is the proxy's control plane.
// It listens on ADMIN_GRPC_ADDR, or 127.0.0.1:50051 when that is unset, and it
// refuses to start without ADMIN_GRPC_TOKEN. The message types are generated in
// internal/api/adminpb and are not edited in this package.
package grpc

import (
	"errors"
	"github.com/ktrubilo9/tryout/internal/admin"
	"github.com/ktrubilo9/tryout/internal/api/adminpb"
	"github.com/ktrubilo9/tryout/internal/proxy/runtime"
	"log/slog"
	"net"
	"os"

	"google.golang.org/grpc"
)

const DefaultAdminAddr = "127.0.0.1:50051"

func NewAdminGRPCServer(rt *runtime.Runtime) (*grpc.Server, net.Listener, error) {
	addr := os.Getenv("ADMIN_GRPC_ADDR")
	if addr == "" {
		addr = DefaultAdminAddr
	}
	token := os.Getenv("ADMIN_GRPC_TOKEN")
	if token == "" {
		return nil, nil, errors.New("ADMIN_GRPC_TOKEN is required")
	}

	slog.Info("Starting Admin gRPC server",
		"port", addr,
	)

	lis, err := net.Listen("tcp", addr)
	if err != nil {
		slog.Error("Failed to listen",
			"error", err,
			"port", addr,
		)
		return nil, nil, err
	}

	grpcServer := grpc.NewServer(
		grpc.UnaryInterceptor(admin.NewGRPCAuthServerInterceptor(token)),
	)
	adminpb.RegisterProxyAdminServer(grpcServer, &AdminGRPCServer{Runtime: rt})

	return grpcServer, lis, nil
}

func ServeAdminGRPC(grpcServer *grpc.Server, lis net.Listener) error {
	slog.Info("Admin gRPC server started",
		"port", lis.Addr().String(),
	)
	return grpcServer.Serve(lis)
}
