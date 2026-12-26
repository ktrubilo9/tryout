package grpc

import (
	"context"
	"fmt"
	"time"

	"github.com/ktrubilo9/tryout/internal/api/adminpb"
	"github.com/ktrubilo9/tryout/internal/proxy/runtime"
	"github.com/ktrubilo9/tryout/internal/trial"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// defaultTrialMinutes makes a forgotten trial end by itself.
const defaultTrialMinutes = 60

func (s *AdminGRPCServer) StartTrial(_ context.Context, req *adminpb.StartTrialRequest) (*adminpb.StartTrialResponse, error) {
	if req.Domain == "" {
		return &adminpb.StartTrialResponse{Error: "domain cannot be empty"}, nil
	}
	minutes := req.DurationMinutes
	if minutes == 0 {
		minutes = defaultTrialMinutes
	}
	run, err := s.Runtime.StartTrial(runtime.TrialRequest{
		Domain:           req.Domain,
		Path:             req.Path,
		BackendIDs:       req.BackendIds,
		SharePercent:     int(req.SharePercent),
		Duration:         time.Duration(minutes) * time.Minute,
		MaxErrorIncrease: int(req.MaxErrorIncrease),
	})
	if err != nil {
		return &adminpb.StartTrialResponse{Error: err.Error()}, nil
	}
	return &adminpb.StartTrialResponse{Success: true, Trial: trialToPB(run, time.Now())}, nil
}

func (s *AdminGRPCServer) GetTrial(context.Context, *adminpb.Empty) (*adminpb.Trial, error) {
	run := s.Runtime.State().Trial
	if run == nil {
		return nil, status.Error(codes.NotFound, "no trial was started since the proxy started")
	}
	return trialToPB(run, time.Now()), nil
}

func (s *AdminGRPCServer) KeepTrial(_ context.Context, req *adminpb.TrialRequest) (*adminpb.BasicResponse, error) {
	if req.Id == "" {
		return fail("id cannot be empty"), nil
	}
	if err := s.Runtime.KeepTrial(req.Id); err != nil {
		return resourceMutationFailure(err)
	}
	return success("Trial kept: its backends now serve the route"), nil
}

func (s *AdminGRPCServer) StopTrial(_ context.Context, req *adminpb.TrialRequest) (*adminpb.BasicResponse, error) {
	if req.Id == "" {
		return fail("id cannot be empty"), nil
	}
	if err := s.Runtime.StopTrial(req.Id); err != nil {
		return fail(err.Error()), nil
	}
	return success("Trial stopped: the current backends serve all clients again"), nil
}

func trialToPB(run *trial.Run, now time.Time) *adminpb.Trial {
	end := run.Ended(now)
	results := run.Results()
	result := &adminpb.Trial{
		Id:                run.ID,
		Domain:            run.Domain,
		Path:              run.Path,
		CurrentBackendIds: run.CurrentBackendIDs,
		BackendIds:        run.TrialBackendIDs,
		SharePercent:      int32(run.SharePercent),
		DurationMinutes:   int32(run.Duration / time.Minute),
		MaxErrorIncrease:  int32(run.MaxErrorIncrease),
		StartedAt:         formatTime(run.StartedAt),
		ExpiresAt:         formatTime(run.StartedAt.Add(run.Duration)),
		Running:           end == nil,
		CanKeep:           end == nil || end.Reason == trial.Expired,
		Current:           trialSideToPB(results.Current),
		Trial:             trialSideToPB(results.Trial),
	}
	if end != nil {
		result.EndReason = string(end.Reason)
		result.EndedAt = formatTime(end.At)
	}
	if d := results.ErrorRateDifference; d != nil {
		result.ErrorRateDifference = &adminpb.TrialInterval{Estimate: d.Estimate, Low: d.Low, High: d.High}
	}
	return result
}

func trialSideToPB(side trial.SideResult) *adminpb.TrialSide {
	classes := make(map[string]uint64, len(side.StatusClasses)-1)
	for class := 1; class < len(side.StatusClasses); class++ {
		classes[fmt.Sprintf("%dxx", class)] = side.StatusClasses[class]
	}
	return &adminpb.TrialSide{
		Requests:               side.Requests,
		Clients:                int32(side.Clients),
		ClientsAtLeast:         side.Clients >= trial.MaxCountedClients,
		ClientsGone:            side.ClientsGone,
		ErrorRate:              side.ErrorRate,
		UserErrors:             side.UserErrors,
		Rescued:                side.Rescued,
		AffectedClients:        int32(side.AffectedClients),
		AffectedClientsAtLeast: side.AffectedClients >= trial.MaxCountedClients,
		Errors: &adminpb.TrialErrors{
			Total:       side.Errors.Total(),
			ServerError: side.Errors.ServerError,
			TimedOut:    side.Errors.TimedOut,
			Failed:      side.Errors.Failed,
			BrokenOff:   side.Errors.BrokenOff,
			NoBackend:   side.Errors.NoBackend,
		},
		StatusClasses:      classes,
		RequestsPerBackend: side.PerBackend,
		LatencyP50Ms:       milliseconds(side.LatencyP50),
		LatencyP95Ms:       milliseconds(side.LatencyP95),
		LatencyP99Ms:       milliseconds(side.LatencyP99),
	}
}

func formatTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}

func milliseconds(d time.Duration) float64 {
	return float64(d) / float64(time.Millisecond)
}
