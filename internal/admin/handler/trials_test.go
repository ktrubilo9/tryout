package handler_test

import (
	"net/http"
	"testing"

	"github.com/ktrubilo9/tryout/internal/admin/handler"
	"github.com/ktrubilo9/tryout/internal/api/adminpb"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestTrialHTTPContract(t *testing.T) {
	const id = "4f2a9c1b7e3d5a60"
	startBody := `{"domain":"app.local","backend_ids":["v2"],"share_percent":5,"max_error_increase":10}`
	startRequest := &adminpb.StartTrialRequest{Domain: "app.local", BackendIds: []string{"v2"}, SharePercent: 5, MaxErrorIncrease: 10}
	trial := &adminpb.Trial{
		Id: id, Domain: "app.local", CurrentBackendIds: []string{"v1"}, BackendIds: []string{"v2"},
		SharePercent: 5, DurationMinutes: 60, MaxErrorIncrease: 10, StartedAt: "2026-12-15T10:00:00Z", ExpiresAt: "2026-12-15T11:00:00Z",
		Running: true, CanKeep: true,
		Current: &adminpb.TrialSide{
			Requests: 3, Clients: 2, Errors: &adminpb.TrialErrors{},
			StatusClasses: map[string]uint64{"2xx": 3}, RequestsPerBackend: map[string]uint64{"v1": 3}, LatencyP50Ms: 1.5,
		},
		Trial:               &adminpb.TrialSide{},
		ErrorRateDifference: &adminpb.TrialInterval{Low: -0.5, High: 0.7},
	}
	// Zeros are written out, so that a client does not have to guess them.
	const emptySide = `{"requests":0,"clients":0,"clients_at_least":false,"clients_gone":0,"error_rate":0,
		"user_errors":0,"rescued":0,"affected_clients":0,"affected_clients_at_least":false,
		"errors":{"total":0,"server_error":0,"timed_out":0,"failed":0,"broken_off":0,"no_backend":0},
		"status_classes":{},"requests_per_backend":{},"latency_p50_ms":0,"latency_p95_ms":0,"latency_p99_ms":0}`
	trialJSON := `{"id":"` + id + `","domain":"app.local","current_backend_ids":["v1"],"backend_ids":["v2"],
		"share_percent":5,"duration_minutes":60,"max_error_increase":10,"started_at":"2026-12-15T10:00:00Z","expires_at":"2026-12-15T11:00:00Z",
		"running":true,"can_keep":true,
		"current":{"requests":3,"clients":2,"clients_at_least":false,"clients_gone":0,"error_rate":0,
			"user_errors":0,"rescued":0,"affected_clients":0,"affected_clients_at_least":false,
			"errors":{"total":0,"server_error":0,"timed_out":0,"failed":0,"broken_off":0,"no_backend":0},
			"status_classes":{"2xx":3},"requests_per_backend":{"v1":3},"latency_p50_ms":1.5,"latency_p95_ms":0,"latency_p99_ms":0},
		"trial":` + emptySide + `,
		"error_rate_difference":{"estimate":0,"low":-0.5,"high":0.7}}`
	rejectedStart := func(name, message string, want int) adminHTTPCase {
		return adminHTTPCase{
			name: name, handler: handler.HandleTrialStart, method: http.MethodPost, path: "/api/trial", body: startBody,
			rpc: "StartTrial", rpcRequest: startRequest, rpcResponse: &adminpb.StartTrialResponse{Error: message},
			wantStatus: want, wantText: "Failed to start trial: " + message,
		}
	}
	action := func(name string, h func(adminpb.ProxyAdminClient) http.HandlerFunc, rpc string) adminHTTPCase {
		return adminHTTPCase{
			name: name, handler: h, method: http.MethodPost, path: "/api/trial/" + id + "/" + name,
			pathParam: "id", pathValue: id, rpc: rpc, rpcRequest: &adminpb.TrialRequest{Id: id},
		}
	}
	with := func(tc adminHTTPCase, name string, change func(*adminHTTPCase)) adminHTTPCase {
		tc.name += ": " + name
		change(&tc)
		return tc
	}
	keep, stop := action("keep", handler.HandleTrialKeep, "KeepTrial"), action("stop", handler.HandleTrialStop, "StopTrial")

	runAdminHTTPCases(t, []adminHTTPCase{
		{
			name: "start", handler: handler.HandleTrialStart, method: http.MethodPost, path: "/api/trial", body: startBody,
			rpc: "StartTrial", rpcRequest: startRequest,
			rpcResponse: &adminpb.StartTrialResponse{Success: true, Trial: trial},
			wantStatus:  http.StatusOK, wantJSON: trialJSON,
		},
		{
			name: "start with an invalid body", handler: handler.HandleTrialStart, method: http.MethodPost, path: "/api/trial",
			body: `{"share_percent":"five"}`, wantStatus: http.StatusBadRequest,
			wantText: "Invalid request body: json: cannot unmarshal string into Go struct field StartTrialRequest.share_percent of type int32",
		},
		rejectedStart("second trial", "a running trial already exists: "+id, http.StatusConflict),
		rejectedStart("unknown host", "virtual host does not exist in config: app.local", http.StatusNotFound),
		rejectedStart("unknown backend", "backend does not exist in config: v2", http.StatusNotFound),
		rejectedStart("unknown route", "path route not found: /api", http.StatusNotFound),
		rejectedStart("invalid share", "trial share must be between 1 and 50 percent", http.StatusBadRequest),
		{
			name: "get", handler: handler.HandleTrialGet, method: http.MethodGet, path: "/api/trial",
			rpc: "GetTrial", rpcRequest: &adminpb.Empty{}, rpcResponse: trial,
			wantStatus: http.StatusOK, wantJSON: trialJSON,
		},
		{
			name: "get without a trial", handler: handler.HandleTrialGet, method: http.MethodGet, path: "/api/trial",
			rpc: "GetTrial", rpcRequest: &adminpb.Empty{},
			rpcError:   status.Error(codes.NotFound, "no trial was started since the proxy started"),
			wantStatus: http.StatusNotFound, wantText: "Failed to get trial: no trial was started since the proxy started",
		},
		with(keep, "kept", func(tc *adminHTTPCase) {
			tc.rpcResponse = &adminpb.BasicResponse{Success: true, Message: "kept"}
			tc.wantStatus, tc.wantJSON = http.StatusOK, `{"success":true,"message":"kept"}`
		}),
		with(keep, "unknown trial", func(tc *adminHTTPCase) {
			tc.rpcResponse = &adminpb.BasicResponse{Error: "trial not found: " + id}
			tc.wantStatus, tc.wantText = http.StatusNotFound, "Failed to keep trial: trial not found: "+id
		}),
		with(keep, "not saved", func(tc *adminHTTPCase) {
			tc.rpcError = status.Error(codes.Internal, "could not persist configuration")
			tc.wantStatus, tc.wantText = http.StatusInternalServerError, "Failed to keep trial: could not persist configuration"
		}),
		with(stop, "stopped", func(tc *adminHTTPCase) {
			tc.rpcResponse = &adminpb.BasicResponse{Success: true, Message: "stopped"}
			tc.wantStatus, tc.wantJSON = http.StatusOK, `{"success":true,"message":"stopped"}`
		}),
		with(stop, "already ended", func(tc *adminHTTPCase) {
			tc.rpcResponse = &adminpb.BasicResponse{Error: "trial has already ended: expired"}
			tc.wantStatus, tc.wantText = http.StatusBadRequest, "Failed to stop trial: trial has already ended: expired"
		}),
		{
			name: "decision of a trial", handler: handler.HandleDecisionsList, method: http.MethodGet, path: "/api/decisions",
			rpc: "GetDecisions", rpcRequest: &adminpb.GetDecisionsRequest{},
			rpcResponse: &adminpb.GetDecisionsResponse{Decisions: []*adminpb.Decision{
				{BackendId: "v2", TrialId: id, TrialSide: "trial"}, {BackendId: "v1"},
			}},
			wantStatus: http.StatusOK,
			wantJSON:   `[{"backend_id":"v2","trial_id":"` + id + `","trial_side":"trial"},{"backend_id":"v1"}]`,
		},
	})
}
