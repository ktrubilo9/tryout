package handler

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/ktrubilo9/tryout/internal/config"
	"github.com/ktrubilo9/tryout/internal/decision"
	"github.com/ktrubilo9/tryout/internal/proxy/runtime"
	"github.com/ktrubilo9/tryout/internal/trial"
)

func answering(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

// newTrialProxy serves app.local with "current" and tests "trial" on half of the
// clients.
func newTrialProxy(t *testing.T, currentURL, trialURL string) (*runtime.Runtime, *trial.Run) {
	t.Helper()
	cfg := forwardingTestConfig(
		&config.BackendConfig{Id: "current", URL: currentURL, Weight: 1, Enabled: true},
		&config.BackendConfig{Id: "trial", URL: trialURL, Weight: 1, Enabled: true},
	)
	cfg.VirtualHosts[0].BackendIDs = []string{"current"}
	rt := newTestRuntime(t, cfg)
	return rt, startHandlerTrial(t, rt, "")
}

func startHandlerTrial(t *testing.T, rt *runtime.Runtime, path string) *trial.Run {
	t.Helper()
	run, err := rt.StartTrial(runtime.TrialRequest{
		Domain: "app.local", Path: path, BackendIDs: []string{"trial"}, SharePercent: 50, Duration: time.Hour,
	})
	if err != nil {
		t.Fatalf("start trial: %v", err)
	}
	return run
}

// clientOn returns the address of a client that is assigned to a side.
func clientOn(t *testing.T, run *trial.Run, side trial.Side) string {
	t.Helper()
	for i := range 200 {
		if address := fmt.Sprintf("192.0.2.%d", i); run.Assign(address).Side == side {
			return address
		}
	}
	t.Fatal("no client found")
	return ""
}

func sendAs(rt *runtime.Runtime, client, method, path string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "http://app.local"+path, nil)
	req.Header.Set("X-Forwarded-For", client)
	rec := httptest.NewRecorder()
	ProxyHandler(rt).ServeHTTP(rec, req)
	return rec
}

func TestTrialServesEachClientFromItsSide(t *testing.T) {
	rt, run := newTrialProxy(t,
		startBackend(t, answering(200, "current")).URL,
		startBackend(t, answering(200, "trial")).URL,
	)
	for _, side := range []trial.Side{trial.Current, trial.Trial} {
		for range 3 {
			if got := sendAs(rt, clientOn(t, run, side), http.MethodGet, "/").Body.String(); got != side.String() {
				t.Errorf("client of side %s was served by %s", side, got)
			}
		}
		d := rt.Decisions.Recent(decision.Filter{}, 1)[0]
		if d.TrialID != run.ID || d.TrialSide != side.String() {
			t.Errorf("decision names trial %q and side %q", d.TrialID, d.TrialSide)
		}
	}
	results := run.Results()
	if results.Current.Requests != 3 || results.Trial.Requests != 3 || results.Trial.PerBackend["trial"] != 3 || results.Trial.LatencyP50 <= 0 {
		t.Errorf("results = %+v", results)
	}

	if err := rt.StopTrial(run.ID); err != nil {
		t.Fatal(err)
	}
	if got := sendAs(rt, clientOn(t, run, trial.Trial), http.MethodGet, "/").Body.String(); got != "current" {
		t.Errorf("after the trial was stopped, %s served the request", got)
	}
	if d := rt.Decisions.Recent(decision.Filter{}, 1)[0]; d.TrialID != "" || run.Results().Trial.Requests != 3 {
		t.Error("a request after the end was attributed to the trial")
	}
}

func TestTrialRescuesUsersButCountsFailures(t *testing.T) {
	const deadURL = "http://127.0.0.1:1"
	tests := []struct {
		name       string
		trialURL   func(t *testing.T) string
		unhealthy  bool
		method     string
		wantStatus int
		wantBody   string
		wantErrors trial.Errors
		wantUsers  uint64
		wantSaved  uint64
		wantHit    int
	}{
		{name: "failed attempt is retried on the current side", method: http.MethodGet,
			wantStatus: 200, wantBody: "current", wantErrors: trial.Errors{Failed: 1}, wantSaved: 1},
		{name: "unsafe request is not retried", method: http.MethodPost,
			wantStatus: 502, wantErrors: trial.Errors{Failed: 1}, wantUsers: 1, wantHit: 1},
		{name: "unhealthy trial backend is replaced", method: http.MethodPost, unhealthy: true,
			wantStatus: 200, wantBody: "current", wantErrors: trial.Errors{NoBackend: 1}, wantSaved: 1},
		{name: "error response is passed on", method: http.MethodGet,
			trialURL:   func(t *testing.T) string { return startBackend(t, answering(500, "broken")).URL },
			wantStatus: 500, wantBody: "broken", wantErrors: trial.Errors{ServerError: 1}, wantUsers: 1, wantHit: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			url := deadURL
			if tt.trialURL != nil {
				url = tt.trialURL(t)
			}
			rt, run := newTrialProxy(t, startBackend(t, answering(200, "current")).URL, url)
			if tt.unhealthy {
				status, _ := rt.State().BackendStatus("trial")
				status.Reset()
			}

			rec := sendAs(rt, clientOn(t, run, trial.Trial), tt.method, "/")
			if rec.Code != tt.wantStatus || tt.wantBody != "" && rec.Body.String() != tt.wantBody {
				t.Errorf("response = %d %q, want %d %q", rec.Code, rec.Body.String(), tt.wantStatus, tt.wantBody)
			}
			results := run.Results()
			if results.Trial.Errors != tt.wantErrors || results.Trial.Requests != 1 || results.Trial.ErrorRate != 1 {
				t.Errorf("trial = %+v, want one request with %+v", results.Trial, tt.wantErrors)
			}
			if results.Trial.UserErrors != tt.wantUsers || results.Trial.Rescued != tt.wantSaved || results.Trial.AffectedClients != tt.wantHit {
				t.Errorf("user errors = %d, rescued = %d, affected = %d, want %d, %d, %d",
					results.Trial.UserErrors, results.Trial.Rescued, results.Trial.AffectedClients, tt.wantUsers, tt.wantSaved, tt.wantHit)
			}
			if results.Current.Requests != 0 {
				t.Errorf("the rescue was counted for the current side: %+v", results.Current)
			}
		})
	}
}

func TestTrialCountsFailuresOfCurrentSideAlike(t *testing.T) {
	rt, run := newTrialProxy(t, "http://127.0.0.1:1", startBackend(t, answering(200, "trial")).URL)
	client := clientOn(t, run, trial.Current)
	if rec := sendAs(rt, client, http.MethodGet, "/"); rec.Code != http.StatusBadGateway {
		t.Errorf("status = %d, the trial backend must not serve clients of the current side", rec.Code)
	}
	status, _ := rt.State().BackendStatus("current")
	status.Reset()
	if rec := sendAs(rt, client, http.MethodGet, "/"); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("status = %d, want 503 without a healthy backend", rec.Code)
	}
	got := run.Results().Current
	if want := (trial.Errors{Failed: 1, NoBackend: 1}); got.Errors != want || got.UserErrors != 2 || got.Rescued != 0 || got.AffectedClients != 1 {
		t.Errorf("current side = %+v, want two user errors and no rescue", got)
	}
}

func TestTrialClientGaveUpIsNeitherErrorNorRescue(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	backend := startBackend(t, func(http.ResponseWriter, *http.Request) {
		close(entered)
		<-release
	})
	t.Cleanup(func() { close(release) })
	rt, run := newTrialProxy(t, startBackend(t, answering(200, "current")).URL, backend.URL)

	req := httptest.NewRequest(http.MethodGet, "http://app.local/", nil)
	req.Header.Set("X-Forwarded-For", clientOn(t, run, trial.Trial))
	ctx, cancel := context.WithCancel(req.Context())
	req = req.WithContext(ctx)
	go func() {
		<-entered
		cancel()
	}()
	ProxyHandler(rt).ServeHTTP(httptest.NewRecorder(), req)

	got := run.Results().Trial
	if got.ClientsGone != 1 || got.Errors != (trial.Errors{}) || got.UserErrors != 0 || got.Rescued != 0 || got.AffectedClients != 0 || got.ErrorRate != 0 {
		t.Errorf("trial = %+v, a client that gave up is neither an error nor a rescue", got)
	}
}

func TestTrialClientLeavingDuringTheBodyIsNotAnError(t *testing.T) {
	started := make(chan struct{})
	backend := startBackend(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "20")
		_, _ = io.WriteString(w, "hi")
		w.(http.Flusher).Flush()
		close(started)
		<-r.Context().Done()
		panic(http.ErrAbortHandler)
	})
	rt, run := newTrialProxy(t, startBackend(t, answering(200, "current")).URL, backend.URL)

	req := httptest.NewRequest(http.MethodGet, "http://app.local/", nil)
	req.Header.Set("X-Forwarded-For", clientOn(t, run, trial.Trial))
	ctx, cancel := context.WithCancel(context.Background())
	req = req.WithContext(ctx)
	go func() {
		<-started
		cancel()
	}()
	func() {
		defer func() { _ = recover() }()
		ProxyHandler(rt).ServeHTTP(httptest.NewRecorder(), req)
	}()

	got := run.Results().Trial
	if got.ClientsGone != 1 || got.Errors.BrokenOff != 0 || got.UserErrors != 0 || got.Rescued != 0 || got.ErrorRate != 0 {
		t.Errorf("trial = %+v, leaving during a successful body is not an error", got)
	}
}

func TestTrialCountsBrokenOffResponses(t *testing.T) {
	broken := startBackend(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "100")
		_, _ = io.WriteString(w, "partial")
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	})
	rt, run := newTrialProxy(t, startBackend(t, answering(200, "current")).URL, broken.URL)

	func() {
		defer func() {
			if recover() == nil {
				t.Error("truncated response was passed off as complete")
			}
		}()
		sendAs(rt, clientOn(t, run, trial.Trial), http.MethodGet, "/")
	}()
	got := run.Results().Trial
	if want := (trial.Errors{BrokenOff: 1}); got.Errors != want || got.UserErrors != 1 || got.Rescued != 0 || got.AffectedClients != 1 {
		t.Errorf("trial = %+v, a broken body is an error for the client", got)
	}
}

func TestTrialCoversOnlyItsRoute(t *testing.T) {
	backend := startBackend(t, answering(200, "current")).URL
	cfg := forwardingTestConfig(
		&config.BackendConfig{Id: "current", URL: backend, Weight: 1, Enabled: true},
		&config.BackendConfig{Id: "trial", URL: startBackend(t, answering(200, "trial")).URL, Weight: 1, Enabled: true},
	)
	cfg.VirtualHosts[0].BackendIDs = []string{"current"}
	cfg.VirtualHosts[0].PathRoutes = []config.PathRoute{
		{Path: "/api", BackendIDs: []string{"current"}},
		{Path: "/inherit"},
	}
	for _, tt := range []struct {
		trialPath string
		want      map[string]string
	}{
		{trialPath: "", want: map[string]string{"/": "trial", "/inherit": "trial", "/api": "current"}},
		{trialPath: "/api", want: map[string]string{"/": "current", "/inherit": "current", "/api/users": "trial"}},
	} {
		rt := newTestRuntime(t, cfg)
		run := startHandlerTrial(t, rt, tt.trialPath)
		client := clientOn(t, run, trial.Trial)
		for path, want := range tt.want {
			if got := sendAs(rt, client, http.MethodGet, path).Body.String(); got != want {
				t.Errorf("trial of %q: %s was served by %s, want %s", tt.trialPath, path, got, want)
			}
		}
	}
}

// Trials start, stop and are kept while requests are running. No request may fail
// because of that, and every counted request must belong to exactly one side.
func TestTrialLifecycleUnderLoad(t *testing.T) {
	rt, first := newTrialProxy(t,
		startBackend(t, answering(200, "current")).URL,
		startBackend(t, answering(200, "trial")).URL,
	)
	if err := rt.StopTrial(first.ID); err != nil {
		t.Fatal(err)
	}

	stop := make(chan struct{})
	var wg sync.WaitGroup
	for worker := range 8 {
		wg.Go(func() {
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				default:
				}
				if rec := sendAs(rt, fmt.Sprintf("10.0.%d.%d", worker, i%250), http.MethodGet, "/"); rec.Code != http.StatusOK {
					t.Errorf("request failed with %d: %s", rec.Code, rec.Body)
					return
				}
			}
		})
	}

	tested, other := "trial", "current"
	for round := range 30 {
		run, err := rt.StartTrial(runtime.TrialRequest{Domain: "app.local", BackendIDs: []string{tested}, SharePercent: 50, Duration: time.Hour})
		if err != nil {
			t.Errorf("start trial: %v", err)
			break
		}
		time.Sleep(5 * time.Millisecond)
		if round%2 == 0 {
			err = rt.StopTrial(run.ID)
		} else if err = rt.KeepTrial(run.ID); err == nil {
			tested, other = other, tested
		}
		if err != nil {
			t.Errorf("end trial: %v", err)
			break
		}
		if total := run.Results().Trial.Errors.Total() + run.Results().Current.Errors.Total(); total != 0 {
			t.Errorf("trial counted %d errors", total)
		}
	}
	close(stop)
	wg.Wait()
}

func TestTrialDoesNotBlameBackendForLostClient(t *testing.T) {
	for status, want := range map[int]uint64{200: 0, 500: 1} {
		release := make(chan struct{})
		streaming := startBackend(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, "first")
			w.(http.Flusher).Flush()
			select {
			case <-release:
			case <-r.Context().Done():
			}
		})
		rt, run := newTrialProxy(t, startBackend(t, answering(200, "current")).URL, streaming.URL)
		client := clientOn(t, run, trial.Trial)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Header.Set("X-Forwarded-For", client)
			ProxyHandler(rt).ServeHTTP(w, r)
		}))
		t.Cleanup(server.Close)

		resp := mustProxyGet(t, server, "/")
		_ = resp.Body.Close() // the client leaves in the middle of the response
		eventually(t, "the request to be counted", func() bool { return run.Results().Trial.Requests == 1 })
		close(release)
		if got := run.Results().Trial; got.Errors.Total() != want || got.ClientsGone != 1-want {
			t.Errorf("status %d: errors = %+v, clients gone = %d", status, got.Errors, got.ClientsGone)
		}
	}
}
