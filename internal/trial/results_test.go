package trial

import (
	"math"
	"sync"
	"testing"
	"time"

	"github.com/ktrubilo9/tryout/internal/decision"
)

func TestRecordClassifiesResults(t *testing.T) {
	run := startTestTrial(t, 5)
	client := Assignment{Side: Trial, client: 1}
	ok := Observation{BackendID: "v2", Outcome: decision.Responded, StatusCode: 200, Latency: time.Millisecond}
	with := func(change func(*Observation)) Observation {
		o := ok
		change(&o)
		return o
	}
	for _, o := range []Observation{
		ok,
		with(func(o *Observation) { o.StatusCode = 404 }),
		with(func(o *Observation) { o.StatusCode = 503 }),
		with(func(o *Observation) { o.StatusCode = 503; o.BrokenOff = true }), // counts once
		with(func(o *Observation) { o.BrokenOff = true }),
		{BackendID: "v2", Outcome: decision.TimedOut},
		{BackendID: "v2", Outcome: decision.Failed},
		{BackendID: "v2", Outcome: decision.ClientGone},
		{Outcome: decision.NoBackend},
	} {
		run.Record(client, o, testStart)
	}
	run.Record(Assignment{Side: Trial, client: 2}, ok, testStart)

	got := run.Results().Trial
	if want := (Errors{ServerError: 2, TimedOut: 1, Failed: 1, BrokenOff: 1, NoBackend: 1}); got.Errors != want {
		t.Errorf("errors = %+v, want %+v", got.Errors, want)
	}
	if want := [6]uint64{2: 3, 4: 1, 5: 2}; got.StatusClasses != want {
		t.Errorf("status classes = %v, want %v", got.StatusClasses, want)
	}
	if got.Requests != 10 || got.Clients != 2 || got.ClientsGone != 1 {
		t.Errorf("requests = %d, clients = %d, clients gone = %d, want 10, 2, 1", got.Requests, got.Clients, got.ClientsGone)
	}
	if got.PerBackend["v2"] != 9 || len(got.PerBackend) != 1 {
		t.Errorf("requests per backend = %v, want 9 for v2", got.PerBackend)
	}
	if want := 6.0 / 9; math.Abs(got.ErrorRate-want) > 1e-9 {
		t.Errorf("error rate = %v, want %v without the abandoned request", got.ErrorRate, want)
	}
}

func TestResultsWithoutRequestsHaveNoDifference(t *testing.T) {
	run := startTestTrial(t, 5)
	run.Record(Assignment{Side: Current}, Observation{Outcome: decision.Responded, StatusCode: 200}, testStart)
	run.Record(Assignment{Side: Trial}, Observation{Outcome: decision.ClientGone}, testStart)

	if difference := run.Results().ErrorRateDifference; difference != nil {
		t.Errorf("difference = %+v, want none without a usable request in the trial", difference)
	}
}

// Example (a) for method 10 in R. G. Newcombe, "Interval estimation for the
// difference between independent proportions", Statistics in Medicine 17 (1998).
func TestRateDifferenceMatchesPublishedExample(t *testing.T) {
	got := rateDifference(independent(56, 70), independent(48, 80))
	want := Interval{Estimate: 0.2, Low: 0.0524, High: 0.3339}
	for _, pair := range [][2]float64{{got.Estimate, want.Estimate}, {got.Low, want.Low}, {got.High, want.High}} {
		if math.Abs(pair[0]-pair[1]) > 0.00005 {
			t.Fatalf("interval = %+v, want %+v", got, want)
		}
	}
}

func independent(errors, requests float64) sample {
	return sample{errors / requests, requests, normalQuantile975}
}

func TestRateDifferenceWithoutErrorsIsUncertain(t *testing.T) {
	got := rateDifference(independent(0, 50), independent(0, 950))
	if got.Estimate != 0 || got.Low >= 0 || got.High < 0.05 {
		t.Errorf("interval after 50 requests without errors = %+v, want it to allow several percent", got)
	}
}

func TestLatencyQuantiles(t *testing.T) {
	var h latencyHistogram
	for i := 1; i <= 1000; i++ {
		h.add(time.Duration(i) * time.Millisecond)
	}
	for q, want := range map[float64]time.Duration{0.5: 500 * time.Millisecond, 0.95: 950 * time.Millisecond, 0.99: 990 * time.Millisecond} {
		if got := h.quantile(q); math.Abs(float64(got-want)) > 0.055*float64(want) {
			t.Errorf("quantile %v = %v, want %v within 5%%", q, got, want)
		}
	}

	var extremes latencyHistogram
	extremes.add(0)
	extremes.add(time.Hour)
	if low, high := extremes.quantile(0.5), extremes.quantile(1); low <= 0 || high < 2*time.Minute {
		t.Errorf("extreme values gave %v and %v", low, high)
	}
	if got := (&latencyHistogram{}).quantile(0.5); got != 0 {
		t.Errorf("quantile without values = %v, want 0", got)
	}
}

func TestTrialEndsWhenShareIsExceeded(t *testing.T) {
	ok := Observation{BackendID: "v2", Outcome: decision.Responded, StatusCode: 200}
	tests := []struct {
		name           string
		current, trial int
		ended          bool
	}{
		{name: "everyone behind one address", trial: 1000, ended: true},
		{name: "too early to tell", trial: 999},
		{name: "twice the share", current: 1800, trial: 200},
		{name: "more than twice the share", current: 1800, trial: 201, ended: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			run := startTestTrial(t, 5)
			for range tt.current {
				run.Record(Assignment{Side: Current}, ok, testStart)
			}
			for range tt.trial {
				run.Record(Assignment{Side: Trial}, ok, testStart)
			}
			end := run.Ended(testStart)
			if (end != nil) != tt.ended || end != nil && end.Reason != ShareExceeded {
				t.Errorf("end = %+v, want share_exceeded = %t", end, tt.ended)
			}
		})
	}
}

func TestClientOutcomeIsSeparateFromJudging(t *testing.T) {
	run := startTestTrial(t, 5)
	twin := startTestTrial(t, 5)
	client := Assignment{Side: Trial, client: 7}
	cases := []struct {
		observation Observation
		received    ClientOutcome
	}{
		{Observation{Outcome: decision.Failed}, ClientOK},
		{Observation{Outcome: decision.NoBackend}, ClientOK},
		{Observation{Outcome: decision.Responded, StatusCode: 500}, ClientError},
		{Observation{Outcome: decision.Responded, StatusCode: 200, BrokenOff: true}, ClientError},
		{Observation{Outcome: decision.ClientGone}, ClientGaveUp},
		{Observation{Outcome: decision.Responded, StatusCode: 404}, ClientOK},
		{Observation{BackendID: "v2", Outcome: decision.TimedOut}, ClientGaveUp},
	}
	for _, tt := range cases {
		run.Record(client, tt.observation, testStart)
		run.NoteClient(client, tt.observation, tt.received)
		twin.Record(client, tt.observation, testStart)
	}

	got, other := run.Results().Trial, twin.Results().Trial
	if got.Errors != other.Errors || got.ErrorRate != other.ErrorRate || got.ClientsGone != other.ClientsGone || got.Requests != other.Requests {
		t.Errorf("judging changed: with client view %+v, without %+v", got, other)
	}
	if got.UserErrors != 2 || got.Rescued != 2 || got.AffectedClients != 1 {
		t.Errorf("user errors = %d, rescued = %d, affected = %d, want 2, 2, 1", got.UserErrors, got.Rescued, got.AffectedClients)
	}
	if diff, twinDiff := run.Results().ErrorRateDifference, twin.Results().ErrorRateDifference; (diff == nil) != (twinDiff == nil) {
		t.Errorf("interval = %v, twin = %v", diff, twinDiff)
	}
}

func TestAffectedClientsAreBounded(t *testing.T) {
	run := startTestTrial(t, 5)
	failed := Observation{Outcome: decision.Failed}
	for client := range uint64(MaxCountedClients) {
		assignment := Assignment{Side: Trial, client: client}
		run.Record(assignment, failed, testStart)
		run.NoteClient(assignment, failed, ClientError)
	}
	extra := Assignment{Side: Trial, client: MaxCountedClients + 1}
	run.Record(extra, failed, testStart)
	run.NoteClient(extra, failed, ClientError)
	got := run.Results().Trial
	if got.AffectedClients != MaxCountedClients || got.UserErrors != uint64(MaxCountedClients)+1 {
		t.Errorf("affected = %d, user errors = %d, want %d and %d", got.AffectedClients, got.UserErrors, MaxCountedClients, MaxCountedClients+1)
	}

	other := startTestTrial(t, 5)
	ok := Observation{Outcome: decision.Responded, StatusCode: 200}
	for client := range uint64(MaxCountedClients) {
		assignment := Assignment{Side: Current, client: client}
		other.Record(assignment, ok, testStart)
		other.NoteClient(assignment, ok, ClientOK)
	}
	bad := Assignment{Side: Current, client: MaxCountedClients + 5}
	other.Record(bad, failed, testStart)
	other.NoteClient(bad, failed, ClientError)
	if got := other.Results().Current; got.AffectedClients != 1 || got.Clients != MaxCountedClients || got.UserErrors != 1 || got.Rescued != 0 {
		t.Errorf("successful clients changed the user-error count: %+v", got)
	}
}

func TestRescuesDoNotChangeTheStop(t *testing.T) {
	stopAt := func(note bool) (requests int, rate float64, reason EndReason) {
		t.Helper()
		run := startTestTrial(t, 20)
		for i := uint64(0); ; i++ {
			side := Current
			observation := Observation{Outcome: decision.Responded, StatusCode: 200}
			if i%5 == 0 {
				side = Trial
				requests++
				observation = Observation{Outcome: decision.Failed}
			}
			assignment := Assignment{Side: side, client: i}
			reason = run.Record(assignment, observation, testStart)
			if note && side == Trial {
				run.NoteClient(assignment, observation, ClientOK)
			}
			if reason != "" || requests > 80 {
				rate = run.Results().Trial.ErrorRate
				if note {
					got := run.Results().Trial
					if got.Rescued != uint64(requests) || got.UserErrors != 0 {
						t.Errorf("rescued = %d, user errors = %d after %d trial requests", got.Rescued, got.UserErrors, requests)
					}
				}
				return requests, rate, reason
			}
		}
	}
	withRequests, withRate, withReason := stopAt(true)
	withoutRequests, withoutRate, withoutReason := stopAt(false)
	if withRequests != withoutRequests || withRate != withoutRate || withReason != withoutReason || withReason != TooManyErrors {
		t.Errorf("stop with rescues = %d requests at rate %v (%s), without = %d at %v (%s)",
			withRequests, withRate, withReason, withoutRequests, withoutRate, withoutReason)
	}
}

func TestCountedClientsAreBounded(t *testing.T) {
	run := startTestTrial(t, 5)
	for client := range uint64(MaxCountedClients + 500) {
		run.Record(Assignment{Side: Current, client: client}, Observation{Outcome: decision.Responded, StatusCode: 200}, testStart)
	}
	if got := run.Results().Current.Clients; got != MaxCountedClients {
		t.Errorf("clients = %d, want %d", got, MaxCountedClients)
	}
}

func TestConcurrentUse(t *testing.T) {
	run := startTestTrial(t, 50)
	const workers, requests = 8, 500
	var wg sync.WaitGroup
	for worker := range workers {
		wg.Go(func() {
			for i := range requests {
				assignment := run.Assign(string(rune('a'+worker)) + string(rune('a'+i%26)))
				run.Record(assignment, Observation{BackendID: "x", Outcome: decision.Responded, StatusCode: 200, Latency: time.Millisecond}, testStart)
				if i%100 == 0 {
					run.Results()
				}
			}
			run.Finish(Stopped, testStart)
		})
	}
	wg.Wait()

	results := run.Results()
	if total := results.Current.Requests + results.Trial.Requests; total != workers*requests {
		t.Errorf("recorded %d requests, want %d", total, workers*requests)
	}
	if end := run.Ended(testStart); end == nil || end.Reason != Stopped {
		t.Errorf("end = %+v, want stopped", end)
	}
}

func BenchmarkAssignAndRecord(b *testing.B) {
	run, err := Start(Definition{TrialBackendIDs: []string{"v2"}, SharePercent: 5, Duration: time.Hour}, testStart)
	if err != nil {
		b.Fatal(err)
	}
	observation := Observation{BackendID: "v1", Outcome: decision.Responded, StatusCode: 200, Latency: time.Millisecond}
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			run.Record(run.Assign("192.0.2.1"), observation, testStart)
		}
	})
}
