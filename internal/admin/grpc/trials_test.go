package grpc

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ktrubilo9/tryout/internal/api/adminpb"
	"github.com/ktrubilo9/tryout/internal/config"
	"github.com/ktrubilo9/tryout/internal/proxy/runtime"
	"github.com/ktrubilo9/tryout/internal/trial"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func newTrialTestServer(t *testing.T) (*AdminGRPCServer, string) {
	t.Helper()
	configPath := filepath.Join(t.TempDir(), "config.json")
	const cfg = `{
		"backends": [
			{"id": "v1", "url": "http://v1:8080", "weight": 1, "enabled": true},
			{"id": "v2", "url": "http://v2:8080", "weight": 1, "enabled": true}
		],
		"virtual_hosts": [{"domain": "app.local", "backend_ids": ["v1"], "path_routes": [{"path": "/api", "backend_ids": ["v1"]}]}]
	}`
	if err := os.WriteFile(configPath, []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}
	rt, err := runtime.NewRuntime(configPath)
	if err != nil {
		t.Fatal(err)
	}
	return &AdminGRPCServer{Runtime: rt}, configPath
}

func validStartTrial() *adminpb.StartTrialRequest {
	return &adminpb.StartTrialRequest{Domain: "app.local", BackendIds: []string{"v2"}, SharePercent: 5}
}

func TestStartTrialRejections(t *testing.T) {
	server, _ := newTrialTestServer(t)
	ctx := t.Context()

	if _, err := server.GetTrial(ctx, &adminpb.Empty{}); status.Code(err) != codes.NotFound {
		t.Errorf("GetTrial before any trial: error = %v, want NotFound", err)
	}

	for name, change := range map[string]func(*adminpb.StartTrialRequest){
		"domain cannot be empty":                     func(r *adminpb.StartTrialRequest) { r.Domain = "" },
		"virtual host does not exist in config":      func(r *adminpb.StartTrialRequest) { r.Domain = "missing.local" },
		"path route not found":                       func(r *adminpb.StartTrialRequest) { r.Path = "/missing" },
		"backend does not exist in config":           func(r *adminpb.StartTrialRequest) { r.BackendIds = []string{"missing"} },
		"trial share must be between":                func(r *adminpb.StartTrialRequest) { r.SharePercent = 51 },
		"trial duration must be positive":            func(r *adminpb.StartTrialRequest) { r.DurationMinutes = -1 },
		"trial error limit must be between":          func(r *adminpb.StartTrialRequest) { r.MaxErrorIncrease = 101 },
		"trial backends are the same as the current": func(r *adminpb.StartTrialRequest) { r.BackendIds = []string{"v1"} },
	} {
		req := validStartTrial()
		change(req)
		resp, err := server.StartTrial(ctx, req)
		if err != nil || resp.Success || !strings.HasPrefix(resp.Error, name) {
			t.Errorf("%s: response = %v, error = %v", name, resp, err)
		}
	}

	if resp, err := server.StartTrial(ctx, validStartTrial()); err != nil || !resp.Success {
		t.Fatalf("start: response = %v, error = %v", resp, err)
	}
	resp, err := server.StartTrial(ctx, validStartTrial())
	if err != nil || resp.Success || !strings.Contains(resp.Error, "already exists") {
		t.Errorf("second trial: response = %v, error = %v", resp, err)
	}
}

func TestTrialSideReportsWhatClientsReceived(t *testing.T) {
	below := trialSideToPB(trial.SideResult{UserErrors: 3, Rescued: 2, AffectedClients: 1, Clients: 2})
	if below.UserErrors != 3 || below.Rescued != 2 || below.AffectedClients != 1 || below.AffectedClientsAtLeast || below.ClientsAtLeast {
		t.Errorf("below the limit = %+v", below)
	}
	capped := trialSideToPB(trial.SideResult{
		UserErrors: uint64(trial.MaxCountedClients) + 10, AffectedClients: trial.MaxCountedClients, Clients: trial.MaxCountedClients,
	})
	if capped.UserErrors != uint64(trial.MaxCountedClients)+10 || capped.AffectedClients != int32(trial.MaxCountedClients) || !capped.AffectedClientsAtLeast || !capped.ClientsAtLeast {
		t.Errorf("at the limit = %+v", capped)
	}
}

func TestTrialLifecycle(t *testing.T) {
	server, configPath := newTrialTestServer(t)
	ctx := t.Context()

	started, err := server.StartTrial(ctx, validStartTrial())
	if err != nil || !started.Success {
		t.Fatalf("start: response = %v, error = %v", started, err)
	}
	got := started.Trial
	if got.DurationMinutes != defaultTrialMinutes || got.MaxErrorIncrease != trial.DefaultMaxErrorIncrease || !got.Running || !got.CanKeep || got.EndReason != "" ||
		!slices.Equal(got.CurrentBackendIds, []string{"v1"}) || !slices.Equal(got.BackendIds, []string{"v2"}) ||
		got.ErrorRateDifference != nil || len(got.Trial.StatusClasses) != 5 || got.Trial.Errors == nil {
		t.Errorf("started trial = %v", got)
	}
	if read, err := server.GetTrial(ctx, &adminpb.Empty{}); err != nil || read.Id != got.Id {
		t.Errorf("GetTrial = %v, %v", read, err)
	}

	if resp, _ := server.StopTrial(ctx, &adminpb.TrialRequest{Id: "other"}); resp.Success || !strings.Contains(resp.Error, "not found") {
		t.Errorf("stopping an unknown trial = %v", resp)
	}
	if resp, _ := server.StopTrial(ctx, &adminpb.TrialRequest{Id: got.Id}); !resp.Success {
		t.Fatalf("stop = %v", resp)
	}
	stopped, _ := server.GetTrial(ctx, &adminpb.Empty{})
	if stopped.Running || stopped.CanKeep || stopped.EndReason != "stopped" || stopped.EndedAt == "" {
		t.Errorf("stopped trial = %v", stopped)
	}
	if resp, _ := server.KeepTrial(ctx, &adminpb.TrialRequest{Id: got.Id}); resp.Success {
		t.Errorf("keeping a stopped trial = %v", resp)
	}

	second, _ := server.StartTrial(ctx, validStartTrial())
	keep := &adminpb.TrialRequest{Id: second.Trial.Id}
	// Prevent SaveConfig from creating its temporary file.
	if err := os.Mkdir(configPath+".tmp", 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := server.KeepTrial(ctx, keep); status.Code(err) != codes.Internal {
		t.Errorf("keeping without saving: error = %v, want Internal", err)
	}
	if err := os.Remove(configPath + ".tmp"); err != nil {
		t.Fatal(err)
	}
	if resp, err := server.KeepTrial(ctx, keep); err != nil || !resp.Success {
		t.Fatalf("keep: response = %v, error = %v", resp, err)
	}
	saved, err := config.LoadConfig(configPath)
	if err != nil || !slices.Equal(saved.VirtualHosts[0].BackendIDs, []string{"v2"}) {
		t.Errorf("saved host = %v, %v", saved, err)
	}
}
