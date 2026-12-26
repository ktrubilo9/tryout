package handler

import (
	"context"
	"net/http"
	"time"

	"github.com/ktrubilo9/tryout/internal/api/adminpb"
	"google.golang.org/grpc"
)

// trialResponse lists every field, including zeros, which the generated
// structs would leave out.
type trialResponse struct {
	ID                  string            `json:"id"`
	Domain              string            `json:"domain"`
	Path                string            `json:"path,omitempty"`
	CurrentBackendIDs   []string          `json:"current_backend_ids"`
	BackendIDs          []string          `json:"backend_ids"`
	SharePercent        int32             `json:"share_percent"`
	DurationMinutes     int32             `json:"duration_minutes"`
	MaxErrorIncrease    int32             `json:"max_error_increase"`
	StartedAt           string            `json:"started_at"`
	ExpiresAt           string            `json:"expires_at"`
	Running             bool              `json:"running"`
	EndReason           string            `json:"end_reason,omitempty"`
	EndedAt             string            `json:"ended_at,omitempty"`
	CanKeep             bool              `json:"can_keep"`
	Current             trialSideResponse `json:"current"`
	Trial               trialSideResponse `json:"trial"`
	ErrorRateDifference *trialInterval    `json:"error_rate_difference,omitempty"`
}

type trialSideResponse struct {
	Requests               uint64            `json:"requests"`
	Clients                int32             `json:"clients"`
	ClientsAtLeast         bool              `json:"clients_at_least"`
	ClientsGone            uint64            `json:"clients_gone"`
	ErrorRate              float64           `json:"error_rate"`
	UserErrors             uint64            `json:"user_errors"`
	Rescued                uint64            `json:"rescued"`
	AffectedClients        int32             `json:"affected_clients"`
	AffectedClientsAtLeast bool              `json:"affected_clients_at_least"`
	Errors                 trialErrors       `json:"errors"`
	StatusClasses          map[string]uint64 `json:"status_classes"`
	RequestsPerBackend     map[string]uint64 `json:"requests_per_backend"`
	LatencyP50Ms           float64           `json:"latency_p50_ms"`
	LatencyP95Ms           float64           `json:"latency_p95_ms"`
	LatencyP99Ms           float64           `json:"latency_p99_ms"`
}

type trialInterval struct {
	Estimate float64 `json:"estimate"`
	Low      float64 `json:"low"`
	High     float64 `json:"high"`
}

type trialErrors struct {
	Total       uint64 `json:"total"`
	ServerError uint64 `json:"server_error"`
	TimedOut    uint64 `json:"timed_out"`
	Failed      uint64 `json:"failed"`
	BrokenOff   uint64 `json:"broken_off"`
	NoBackend   uint64 `json:"no_backend"`
}

func newTrialResponse(t *adminpb.Trial) trialResponse {
	response := trialResponse{
		ID: t.Id, Domain: t.Domain, Path: t.Path,
		CurrentBackendIDs: nonNil(t.CurrentBackendIds), BackendIDs: nonNil(t.BackendIds),
		SharePercent: t.SharePercent, DurationMinutes: t.DurationMinutes, MaxErrorIncrease: t.MaxErrorIncrease,
		StartedAt: t.StartedAt, ExpiresAt: t.ExpiresAt,
		Running: t.Running, EndReason: t.EndReason, EndedAt: t.EndedAt, CanKeep: t.CanKeep,
		Current: newTrialSideResponse(t.Current), Trial: newTrialSideResponse(t.Trial),
	}
	if d := t.ErrorRateDifference; d != nil {
		response.ErrorRateDifference = &trialInterval{Estimate: d.Estimate, Low: d.Low, High: d.High}
	}
	return response
}

func newTrialSideResponse(s *adminpb.TrialSide) trialSideResponse {
	e := s.GetErrors()
	response := trialSideResponse{
		Requests: s.GetRequests(), Clients: s.GetClients(), ClientsAtLeast: s.GetClientsAtLeast(),
		ClientsGone: s.GetClientsGone(), ErrorRate: s.GetErrorRate(),
		UserErrors: s.GetUserErrors(), Rescued: s.GetRescued(),
		AffectedClients: s.GetAffectedClients(), AffectedClientsAtLeast: s.GetAffectedClientsAtLeast(),
		Errors: trialErrors{
			Total: e.GetTotal(), ServerError: e.GetServerError(), TimedOut: e.GetTimedOut(),
			Failed: e.GetFailed(), BrokenOff: e.GetBrokenOff(), NoBackend: e.GetNoBackend(),
		},
		StatusClasses: s.GetStatusClasses(), RequestsPerBackend: s.GetRequestsPerBackend(),
		LatencyP50Ms: s.GetLatencyP50Ms(), LatencyP95Ms: s.GetLatencyP95Ms(), LatencyP99Ms: s.GetLatencyP99Ms(),
	}
	if response.StatusClasses == nil {
		response.StatusClasses = map[string]uint64{}
	}
	if response.RequestsPerBackend == nil {
		response.RequestsPerBackend = map[string]uint64{}
	}
	return response
}

func nonNil(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

func HandleTrialStart(proxyClient adminpb.ProxyAdminClient) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		logRequest(r)

		var req adminpb.StartTrialRequest
		if err := decodeAdminJSON(r.Body, &req); err != nil {
			respondAdminJSONError(w, err)
			return
		}
		resp, err := proxyClient.StartTrial(ctx, &req)
		if err != nil {
			respondAdminRPCError(w, "Failed to start trial", err)
			return
		}
		if !resp.Success {
			http.Error(w, "Failed to start trial: "+resp.Error, clientErrorStatus(resp.Error))
			return
		}
		respondJSON(w, newTrialResponse(resp.Trial))
	}
}

func HandleTrialGet(proxyClient adminpb.ProxyAdminClient) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		logRequest(r)

		resp, err := proxyClient.GetTrial(ctx, &adminpb.Empty{})
		if err != nil {
			respondAdminRPCError(w, "Failed to get trial", err)
			return
		}
		respondJSON(w, newTrialResponse(resp))
	}
}

func HandleTrialKeep(proxyClient adminpb.ProxyAdminClient) http.HandlerFunc {
	return handleTrialAction("keep", proxyClient.KeepTrial)
}

func HandleTrialStop(proxyClient adminpb.ProxyAdminClient) http.HandlerFunc {
	return handleTrialAction("stop", proxyClient.StopTrial)
}

func handleTrialAction(
	action string,
	call func(context.Context, *adminpb.TrialRequest, ...grpc.CallOption) (*adminpb.BasicResponse, error),
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if id == "" {
			http.Error(w, "Missing id in path", http.StatusBadRequest)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		logRequest(r)

		resp, err := call(ctx, &adminpb.TrialRequest{Id: id})
		if err != nil {
			respondAdminRPCError(w, "Failed to "+action+" trial", err)
			return
		}
		if !resp.Success {
			http.Error(w, "Failed to "+action+" trial: "+resp.Error, clientErrorStatus(resp.Error))
			return
		}
		respondJSON(w, resp)
	}
}
