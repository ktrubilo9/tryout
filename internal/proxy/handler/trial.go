package handler

import (
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/ktrubilo9/tryout/internal/config"
	"github.com/ktrubilo9/tryout/internal/decision"
	"github.com/ktrubilo9/tryout/internal/proxy/runtime"
	"github.com/ktrubilo9/tryout/internal/trial"
)

// trialRequest follows one request of a route that is part of a trial. A nil
// trialRequest stands for a request outside of any trial.
type trialRequest struct {
	run         *trial.Run
	assignment  trial.Assignment
	observation *trial.Observation // of the first attempt, nil before it
	received    trial.ClientOutcome
}

// joinTrial assigns a request to a side if its route is being tested.
// backendsFrom is the path of the route whose backends serve the request, or
// empty for those of the virtual host.
func joinTrial(current *runtime.RuntimeState, r *http.Request, vhost *config.VirtualHost, backendsFrom string, now time.Time) *trialRequest {
	run := current.ActiveTrial(now)
	if run == nil || run.Domain != vhost.Domain || run.Path != backendsFrom {
		return nil
	}
	return &trialRequest{run: run, assignment: run.Assign(clientAddress(r))}
}

func (t *trialRequest) usesTrialBackends() bool {
	return t != nil && t.assignment.Side == trial.Trial
}

func (t *trialRequest) describe(d *decision.Decision) {
	if t != nil {
		d.TrialID, d.TrialSide = t.run.ID, t.assignment.Side.String()
	}
}

// observe notes the result of an attempt. Only the first one counts: the trial
// must not look better because the proxy rescued a request.
func (t *trialRequest) observe(outcome decision.Outcome, backendID string, statusCode int, latency time.Duration) {
	if t == nil || t.observation != nil {
		return
	}
	t.observation = &trial.Observation{
		BackendID:  backendID,
		Outcome:    outcome,
		StatusCode: statusCode,
		Latency:    latency,
	}
}

// bodyBroken notes that the response ended early because of the backend.
func (t *trialRequest) bodyBroken() {
	if t != nil && t.observation != nil && t.observation.Outcome == decision.Responded {
		t.observation.BrokenOff = true
	}
}

// clientLeft notes that the client gave up during the response. An error that
// the backend had already answered with remains an error.
func (t *trialRequest) clientLeft() {
	if t != nil && t.observation != nil && t.observation.Outcome == decision.Responded &&
		t.observation.StatusCode < http.StatusInternalServerError {
		t.observation.Outcome = decision.ClientGone
	}
}

// clientReceived notes what this client got. The first call wins, so a later
// event cannot turn an error into a give-up or the other way around.
func (t *trialRequest) clientReceived(outcome trial.ClientOutcome) {
	if t != nil && t.received == 0 {
		t.received = outcome
	}
}

func (t *trialRequest) record() {
	if t == nil || t.observation == nil {
		return
	}
	reason := t.run.Record(t.assignment, *t.observation, time.Now())
	if t.received != 0 {
		t.run.NoteClient(t.assignment, *t.observation, t.received)
	}
	if reason != "" {
		slog.Warn("Trial ended by itself",
			"trial", t.run.ID,
			"reason", reason,
			"host", t.run.Domain,
			"share_percent", t.run.SharePercent,
		)
	}
}

// clientAddress returns the address ClientIPResolver determined. Without that
// middleware it is the address of the peer.
func clientAddress(r *http.Request) string {
	if address := r.Header.Get("X-Forwarded-For"); address != "" {
		return address
	}
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	return host
}
