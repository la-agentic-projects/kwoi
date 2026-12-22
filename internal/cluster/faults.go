package cluster

import (
	"errors"
	"fmt"
	"hash/fnv"
	"math/rand"
	"net/http"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Faults is a per-cluster API fault profile (task 14): every request to the cluster's API is
// delayed and may fail or hang, decided by a per-cluster PRNG. A nil profile costs nothing.
type Faults struct {
	// Latency is added to every request (for watches: before the stream is established).
	Latency metav1.Duration `json:"latency,omitempty"`
	// Jitter varies the latency uniformly within ±Jitter (never below zero).
	Jitter metav1.Duration `json:"jitter,omitempty"`
	// ErrorRate (0–1) is the probability that a request fails with ErrorCode.
	ErrorRate float64 `json:"errorRate,omitempty"`
	// ErrorCode is 429, 500 or 503 (default 503). 429 and 503 carry Retry-After.
	ErrorCode int `json:"errorCode,omitempty"`
	// TimeoutRate (0–1) is the probability that a request hangs until the client gives up or
	// TimeoutAfter passes; the connection is then aborted without a response.
	TimeoutRate float64 `json:"timeoutRate,omitempty"`
	// TimeoutAfter caps how long a timed-out request hangs (default 60s).
	TimeoutAfter metav1.Duration `json:"timeoutAfter,omitempty"`
	// Verbs limits the profile to these request verbs (get, list, watch, create, update, patch,
	// delete, deletecollection); empty means all.
	Verbs []string `json:"verbs,omitempty"`
	// WatchDisconnectAfter closes open watches cleanly after this time (±WatchDisconnectJitter),
	// as kube-apiserver does with --min-request-timeout; clients rewatch from their last RV.
	WatchDisconnectAfter  metav1.Duration `json:"watchDisconnectAfter,omitempty"`
	WatchDisconnectJitter metav1.Duration `json:"watchDisconnectJitter,omitempty"`
	// WatchDropRate (0–1) is the probability that a watch is cut abruptly (stream reset, no
	// final chunk) at its disconnect time, or at a random time within DefaultWatchDropWindow
	// when WatchDisconnectAfter is not set.
	WatchDropRate float64 `json:"watchDropRate,omitempty"`
	// Seed makes decisions reproducible; 0 derives the seed from the cluster name.
	Seed int64 `json:"seed,omitempty"`
}

// DefaultTimeoutAfter is used when Faults.TimeoutAfter is not set.
const DefaultTimeoutAfter = 60 * time.Second

// DefaultWatchDropWindow bounds when a dropped watch is cut if WatchDisconnectAfter is unset.
const DefaultWatchDropWindow = 60 * time.Second

// IsZero reports whether the profile injects nothing (it is then stored as nil).
func (f *Faults) IsZero() bool {
	return f == nil || (f.Latency.Duration == 0 && f.Jitter.Duration == 0 && f.ErrorRate == 0 && f.TimeoutRate == 0 &&
		f.WatchDisconnectAfter.Duration == 0 && f.WatchDropRate == 0)
}

// Validate checks rates, codes and durations.
func (f *Faults) Validate() error {
	if f == nil {
		return nil
	}
	switch {
	case f.ErrorRate < 0 || f.ErrorRate > 1:
		return errors.New("faults.errorRate must be between 0 and 1")
	case f.TimeoutRate < 0 || f.TimeoutRate > 1:
		return errors.New("faults.timeoutRate must be between 0 and 1")
	case f.ErrorRate+f.TimeoutRate > 1:
		return errors.New("faults.errorRate + faults.timeoutRate must not exceed 1")
	case f.WatchDropRate < 0 || f.WatchDropRate > 1:
		return errors.New("faults.watchDropRate must be between 0 and 1")
	case f.Latency.Duration < 0 || f.Jitter.Duration < 0 || f.TimeoutAfter.Duration < 0 ||
		f.WatchDisconnectAfter.Duration < 0 || f.WatchDisconnectJitter.Duration < 0:
		return errors.New("faults durations must not be negative")
	}
	switch f.ErrorCode {
	case 0, http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusServiceUnavailable:
	default:
		return fmt.Errorf("faults.errorCode %d not supported (429, 500, 503)", f.ErrorCode)
	}
	for _, v := range f.Verbs {
		switch v {
		case "get", "list", "watch", "create", "update", "patch", "delete", "deletecollection":
		default:
			return fmt.Errorf("faults.verbs: unknown verb %q", v)
		}
	}
	return nil
}

// FaultDecision is what happens to one request.
type FaultDecision struct {
	Delay        time.Duration
	ErrorCode    int           // non-zero: answer with this status
	Timeout      bool          // hang, then abort the connection
	TimeoutAfter time.Duration // cap for Timeout
}

// faultState is the per-cluster PRNG, reset whenever the profile changes.
type faultState struct {
	profile *Faults
	rng     *rand.Rand
}

func faultSeed(name string, f *Faults) int64 {
	if f.Seed != 0 {
		return f.Seed
	}
	h := fnv.New64a()
	_, _ = h.Write([]byte(name))
	return int64(h.Sum64())
}

// setFaults installs a profile copy and a fresh PRNG (caller holds c.mu for writing).
func (c *Cluster) setFaultsLocked(f *Faults) {
	if f.IsZero() {
		c.faults.Store(nil)
		return
	}
	p := *f
	p.Verbs = append([]string(nil), f.Verbs...)
	c.faults.Store(&faultState{profile: &p, rng: rand.New(rand.NewSource(faultSeed(c.Name, &p)))})
}

// HasFaults reports whether a fault profile is active (one atomic load).
func (c *Cluster) HasFaults() bool { return c.faults.Load() != nil }

// DecideFault returns the fault for one request with the given verb; ok is false when no
// profile applies. Decisions for a sequential request sequence are reproducible.
func (c *Cluster) DecideFault(verb string) (d FaultDecision, ok bool) {
	st := c.faults.Load()
	if st == nil {
		return d, false
	}
	p := st.profile
	if len(p.Verbs) > 0 {
		match := false
		for _, v := range p.Verbs {
			if v == verb {
				match = true
				break
			}
		}
		if !match {
			return d, false
		}
	}
	c.faultMu.Lock()
	jitter := st.rng.Float64()
	roll := st.rng.Float64()
	c.faultMu.Unlock()

	d.Delay = p.Latency.Duration
	if p.Jitter.Duration > 0 {
		d.Delay += time.Duration((jitter*2 - 1) * float64(p.Jitter.Duration))
		if d.Delay < 0 {
			d.Delay = 0
		}
	}
	switch {
	case roll < p.ErrorRate:
		d.ErrorCode = p.ErrorCode
		if d.ErrorCode == 0 {
			d.ErrorCode = http.StatusServiceUnavailable
		}
	case roll < p.ErrorRate+p.TimeoutRate:
		d.Timeout = true
		d.TimeoutAfter = p.TimeoutAfter.Duration
		if d.TimeoutAfter == 0 {
			d.TimeoutAfter = DefaultTimeoutAfter
		}
	}
	return d, true
}

func (f *Faults) hasWatchFaults() bool {
	return f != nil && (f.WatchDisconnectAfter.Duration > 0 || f.WatchDropRate > 0)
}

// WatchDecision is how an established watch ends early; zero After means no fault.
type WatchDecision struct {
	After time.Duration
	Drop  bool // abrupt cut instead of a clean close
}

// DecideWatch returns the disruption for a new watch (watch faults honor the verb filter).
func (c *Cluster) DecideWatch() (d WatchDecision) {
	st := c.faults.Load()
	if st == nil {
		return d
	}
	p := st.profile
	if p.WatchDisconnectAfter.Duration == 0 && p.WatchDropRate == 0 {
		return d
	}
	if len(p.Verbs) > 0 {
		match := false
		for _, v := range p.Verbs {
			match = match || v == "watch"
		}
		if !match {
			return d
		}
	}
	c.faultMu.Lock()
	jitter, roll, window := st.rng.Float64(), st.rng.Float64(), st.rng.Float64()
	c.faultMu.Unlock()
	d.Drop = roll < p.WatchDropRate
	if p.WatchDisconnectAfter.Duration > 0 {
		d.After = p.WatchDisconnectAfter.Duration + time.Duration((jitter*2-1)*float64(p.WatchDisconnectJitter.Duration))
	} else if d.Drop {
		d.After = time.Duration(window * float64(DefaultWatchDropWindow))
	}
	if d.After <= 0 && (d.Drop || p.WatchDisconnectAfter.Duration > 0) {
		d.After = time.Millisecond
	}
	return d
}
