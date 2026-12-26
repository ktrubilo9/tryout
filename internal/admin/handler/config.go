// Package handler is the JSON API in front of the gRPC control plane.
// It does not keep a second copy of the configuration.
package handler

import (
	"context"
	"github.com/ktrubilo9/tryout/internal/api/adminpb"
	"net/http"
	"time"
)

func HandleServerConfig(proxyClient adminpb.ProxyAdminClient) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		logRequest(r)

		switch r.Method {
		case http.MethodGet:
			resp, err := proxyClient.GetServerConfig(ctx, &adminpb.Empty{})
			if err != nil {
				respondAdminRPCError(w, "Failed to get server config", err)
				return
			}
			respondJSON(w, resp)
		case http.MethodPut:
			var req adminpb.ServerConfig
			if err := decodeAdminJSON(r.Body, &req); err != nil {
				respondAdminJSONError(w, err)
				return
			}
			resp, err := proxyClient.SetServerConfig(ctx, &req)
			if err != nil {
				respondAdminRPCError(w, "Failed to set server config", err)
				return
			}
			if !resp.Success {
				status := clientErrorStatus(resp.Error)
				http.Error(w, "Failed to set server config: "+resp.Error, status)
				return
			}
			respondJSON(w, resp)
		default:
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		}
	}
}

func HandleLoadBalancerConfig(proxyClient adminpb.ProxyAdminClient) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		logRequest(r)

		switch r.Method {
		case http.MethodGet:
			resp, err := proxyClient.GetLoadBalancer(ctx, &adminpb.Empty{})
			if err != nil {
				respondAdminRPCError(w, "Failed to get load balancer config", err)
				return
			}
			respondJSON(w, resp)
		case http.MethodPut:
			var req adminpb.LoadBalancerConfig
			if err := decodeAdminJSON(r.Body, &req); err != nil {
				respondAdminJSONError(w, err)
				return
			}
			resp, err := proxyClient.SetLoadBalancer(ctx, &req)
			if err != nil {
				respondAdminRPCError(w, "Failed to set load balancer config", err)
				return
			}
			if !resp.Success {
				status := clientErrorStatus(resp.Error)
				http.Error(w, "Failed to set load balancer config: "+resp.Error, status)
				return
			}
			respondJSON(w, resp)
		default:
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		}
	}
}
