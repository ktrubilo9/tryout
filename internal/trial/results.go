package trial

import (
	"maps"
	"math"
	"sync"
	"time"

	"github.com/ktrubilo9/tryout/internal/decision"
)

const (
	// MaxCountedClients bounds the memory used to count distinct clients.
	MaxCountedClients = 1000

	// A trial ends if it gets more than maxShareFactor times its share, judged
	// from minRequestsForShare requests on.
	maxShareFactor      = 2
	minRequestsForShare = 1000
)

// Observation is the result of the first attempt to serve a request. Later
// attempts must not be recorded: a successful retry would hide the failure.
type Observation struct {
	// BackendID is the backend that was tried, empty if none was available.
	BackendID string
	Outcome   decision.Outcome
	// StatusCode is 0 without a response.
	StatusCode int
	// BrokenOff means that the backend failed after sending the headers.
	BrokenOff bool
	// Latency is the time until the response headers arrived.
	Latency time.Duration
}

// Errors counts failures by kind. Every failed request counts once.
type Errors struct {
	ServerError uint64 // answered with 5xx
	TimedOut    uint64
	Failed      uint64 // could not be exchanged with the backend
	BrokenOff   uint64
	NoBackend   uint64 // no backend of this side was available
}

func (e Errors) Total() uint64 {
	return e.ServerError + e.TimedOut + e.Failed + e.BrokenOff + e.NoBackend
}

// recorder collects the observations of one side.
type recorder struct {
	mu          sync.Mutex
	requests    uint64
	clientsGone uint64
	errors      Errors
	classes     [6]uint64 // by first digit of the status code
	perBackend  map[string]uint64
	clients     map[uint64]struct{}
	latency     latencyHistogram
	groups      [clientGroups]clientGroup

	// What clients received. Separate from the first-attempt counts above, and
	// not an input to the error rate or the decision to stop.
	userErrors uint64
	rescued    uint64
	affected   map[uint64]struct{}
}

// ClientOutcome is what the client received. It can differ from Observation,
// which records only the first attempt.
type ClientOutcome uint8

const (
	// ClientOK means the client got a finished response below 500. A 4xx is included.
	ClientOK ClientOutcome = iota + 1
	// ClientError means a 5xx answer, a 502 or 503 from the proxy, or a body that broke off.
	ClientError
	// ClientGaveUp means the client left before the response finished. It is not an error.
	ClientGaveUp
)

// Record adds the result of a request to the side its client was assigned to, no
// matter which backend served it in the end. If this ended the trial, it returns
// the reason, otherwise an empty one.
func (r *Run) Record(a Assignment, o Observation, now time.Time) EndReason {
	requests := r.sides[a.Side].add(a.client, o)
	if a.Side != Trial || r.end.Load() != nil {
		return ""
	}
	var reason EndReason
	switch {
	case r.clearlyWorse(requests):
		reason = TooManyErrors
	case r.shareExceeded(requests):
		reason = ShareExceeded
	default:
		return ""
	}
	if !r.Finish(reason, now) {
		return ""
	}
	return reason
}

func (r *Run) shareExceeded(trialRequests uint64) bool {
	total := trialRequests + r.sides[Current].count()
	return total >= minRequestsForShare && trialRequests*100 > total*uint64(r.SharePercent)*maxShareFactor
}

func (s *recorder) count() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.requests
}

// NoteClient records what the client received. Call it after Record. It does
// not change the error rate, the interval, or whether the trial stops.
// A client that gave up is neither a user error nor a rescue. Rescued means
// the first attempt failed and the client still finished without an error.
func (r *Run) NoteClient(a Assignment, o Observation, received ClientOutcome) {
	r.sides[a.Side].noteClient(a.client, o, received)
}

func (s *recorder) noteClient(client uint64, o Observation, received ClientOutcome) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch received {
	case ClientError:
		s.userErrors++
		if s.affected == nil {
			s.affected = make(map[uint64]struct{})
		}
		if len(s.affected) < MaxCountedClients {
			s.affected[client] = struct{}{}
		}
	case ClientOK:
		if attemptFailed(o) {
			s.rescued++
		}
	}
}

// attemptFailed reports whether the first attempt counts as an error. It follows
// the same cases as add, and it ignores a client that gave up.
func attemptFailed(o Observation) bool {
	switch o.Outcome {
	case decision.ClientGone:
		return false
	case decision.TimedOut, decision.NoBackend:
		return true
	case decision.Responded:
		return o.StatusCode >= 500 || o.BrokenOff
	default:
		return true
	}
}

func (s *recorder) add(client uint64, o Observation) (requests uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.requests++
	if s.clients == nil {
		s.clients = make(map[uint64]struct{})
		s.perBackend = make(map[string]uint64)
	}
	if len(s.clients) < MaxCountedClients {
		s.clients[client] = struct{}{}
	}
	if o.BackendID != "" {
		s.perBackend[o.BackendID]++
	}
	errorsBefore := s.errors.Total()

	switch o.Outcome {
	case decision.ClientGone:
		s.clientsGone++
	case decision.TimedOut:
		s.errors.TimedOut++
	case decision.NoBackend:
		s.errors.NoBackend++
	case decision.Responded:
		if class := o.StatusCode / 100; class > 0 && class < len(s.classes) {
			s.classes[class]++
		}
		s.latency.add(o.Latency)
		if o.StatusCode >= 500 {
			s.errors.ServerError++
		} else if o.BrokenOff {
			s.errors.BrokenOff++
		}
	default:
		s.errors.Failed++
	}

	if o.Outcome != decision.ClientGone {
		group := &s.groups[client%clientGroups]
		group.requests++
		group.errors += s.errors.Total() - errorsBefore
	}
	return s.requests
}

// SideResult summarizes one side.
type SideResult struct {
	Requests uint64
	// Clients is exact below MaxCountedClients and means "at least" from there.
	Clients int
	// ClientsGone counts requests given up by the client. They say nothing
	// definite about the backend, so they are left out of ErrorRate.
	ClientsGone uint64
	Errors      Errors
	ErrorRate   float64 // from 0 to 1
	// UserErrors, Rescued and AffectedClients describe what clients received.
	// They are not used to judge the trial or to stop it. AffectedClients is
	// exact below MaxCountedClients and means "at least" from there.
	UserErrors      uint64
	Rescued         uint64
	AffectedClients int
	// StatusClasses counts responses by the first digit of their status code.
	StatusClasses [6]uint64
	PerBackend    map[string]uint64

	LatencyP50, LatencyP95, LatencyP99 time.Duration
}

// judged is the number of requests that count for the error rate.
func (s SideResult) judged() uint64 {
	return s.Requests - s.ClientsGone
}

// Results compares both sides.
type Results struct {
	Current, Trial SideResult
	// ErrorRateDifference is nil while one side has no usable requests.
	ErrorRateDifference *Interval
}

// Results returns the numbers collected so far. Requests that were already on
// their way when the trial ended may still be added.
func (r *Run) Results() Results {
	var results Results
	var current, trial spread
	results.Current, current = r.sides[Current].result()
	results.Trial, trial = r.sides[Trial].result()
	if trial.requests > 0 && current.requests > 0 {
		difference := compare(trial, current, quantile975)
		results.ErrorRateDifference = &difference
	}
	return results
}

func (s *recorder) result() (SideResult, spread) {
	s.mu.Lock()
	defer s.mu.Unlock()

	result := SideResult{
		Requests:        s.requests,
		Clients:         len(s.clients),
		ClientsGone:     s.clientsGone,
		Errors:          s.errors,
		UserErrors:      s.userErrors,
		Rescued:         s.rescued,
		AffectedClients: len(s.affected),
		StatusClasses:   s.classes,
		PerBackend:      maps.Clone(s.perBackend),
		LatencyP50:      s.latency.quantile(0.50),
		LatencyP95:      s.latency.quantile(0.95),
		LatencyP99:      s.latency.quantile(0.99),
	}
	if judged := result.judged(); judged > 0 {
		result.ErrorRate = float64(s.errors.Total()) / float64(judged)
	}
	return result, s.spread()
}

// Interval is an estimate with its 95% confidence interval.
type Interval struct {
	Estimate, Low, High float64
}

// sample is an error rate with the number of independent requests it is worth
// and the quantile for its 95% interval.
type sample struct {
	rate, requests, quantile float64
}

// rateDifference estimates how much higher the first rate is than the second,
// with Newcombe's score interval. Unlike the usual approximation it still works
// for rates near zero.
func rateDifference(first, second sample) Interval {
	rate1, low1, high1 := wilson(first)
	rate2, low2, high2 := wilson(second)
	difference := rate1 - rate2
	return Interval{
		Estimate: difference,
		Low:      difference - math.Hypot(rate1-low1, high2-rate2),
		High:     difference + math.Hypot(high1-rate1, rate2-low2),
	}
}

const normalQuantile975 = 1.959964

// wilson returns a rate with its score interval.
func wilson(s sample) (rate, low, high float64) {
	z, n := s.quantile, s.requests
	rate = s.rate
	center := (rate + z*z/(2*n)) / (1 + z*z/n)
	margin := z / (1 + z*z/n) * math.Sqrt(rate*(1-rate)/n+z*z/(4*n*n))
	return rate, max(center-margin, 0), min(center+margin, 1)
}

const (
	latencyBuckets  = 150
	shortestLatency = 100 * time.Microsecond
	// bucketGrowth is the ratio between the bounds of a bucket. 150 buckets reach
	// from 0.1 ms to more than two minutes.
	bucketGrowth = 1.1
)

// latencyHistogram has buckets that are 10% wide, so that a quantile is at most
// 5% off no matter how fast the backend is.
type latencyHistogram struct {
	counts [latencyBuckets]uint64
	total  uint64
}

func (h *latencyHistogram) add(d time.Duration) {
	bucket := 0
	if d > shortestLatency {
		bucket = int(math.Log(float64(d)/float64(shortestLatency)) / math.Log(bucketGrowth))
	}
	h.counts[min(bucket, latencyBuckets-1)]++
	h.total++
}

// quantile returns the middle of the bucket that contains the quantile, or 0
// without any values.
func (h *latencyHistogram) quantile(q float64) time.Duration {
	if h.total == 0 {
		return 0
	}
	rank := max(uint64(math.Ceil(q*float64(h.total))), 1)
	var seen uint64
	for bucket, count := range h.counts {
		if seen += count; seen >= rank {
			return time.Duration(float64(shortestLatency) * math.Pow(bucketGrowth, float64(bucket)+0.5))
		}
	}
	return 0
}
