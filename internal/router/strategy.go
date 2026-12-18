package router

import (
	"sort"
	"sync"
	"time"

	"github.com/SadisticGG/switchyard/internal/config"
)

// latencyStale is how old a target's latency figure may be before the
// latency strategy treats it as unknown. Unknown sorts first, so a target that
// lost the race gets one request to re-measure it about once per this period.
const latencyStale = time.Minute

// ewmaAlpha weights the newest sample. 0.3 forgets a spike within ~10 requests.
const ewmaAlpha = 0.3

// ewma is an exponentially weighted moving average of successful attempt latency.
type ewma struct {
	mu      sync.Mutex
	value   float64 // seconds
	updated time.Time
}

func (e *ewma) add(d time.Duration, now time.Time) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.updated.IsZero() || now.Sub(e.updated) > latencyStale {
		e.value = d.Seconds()
	} else {
		e.value = ewmaAlpha*d.Seconds() + (1-ewmaAlpha)*e.value
	}
	e.updated = now
}

// get returns the average, or ok=false when there is no recent sample.
func (e *ewma) get(now time.Time) (time.Duration, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.updated.IsZero() || now.Sub(e.updated) > latencyStale {
		return 0, false
	}
	return time.Duration(e.value * float64(time.Second)), true
}

// order returns the route's targets in the order to try them. Whatever the
// strategy, every target stays in the list: the ones after the first are the
// fallbacks. The latency strategy compares like with like: completions by
// total time, streams by time to open.
func (r *Router) order(rt *route, stream bool) []*target {
	targets := append([]*target(nil), rt.targets...)
	if len(targets) < 2 {
		return targets
	}
	switch rt.strategy {
	case config.StrategyWeighted:
		// Draw the first target by weight among those that can take traffic
		// now, so an open breaker's share moves to the others instead of
		// turning into a fallback hop on every request.
		total := 0
		for _, t := range targets {
			if r.available(t) {
				total += t.weight
			}
		}
		if total == 0 {
			return targets
		}
		n := r.randIntN(total)
		for i, t := range targets {
			if !r.available(t) {
				continue
			}
			if n < t.weight {
				copy(targets[1:i+1], targets[:i])
				targets[0] = t
				break
			}
			n -= t.weight
		}
	case config.StrategyLatency:
		now := r.now()
		key := func(t *target) time.Duration {
			d, ok := t.stats(stream).get(now)
			if !ok {
				return -1 // unknown: measure it
			}
			return d
		}
		sort.SliceStable(targets, func(i, j int) bool {
			ai, aj := r.available(targets[i]), r.available(targets[j])
			if ai != aj {
				return ai
			}
			return key(targets[i]) < key(targets[j])
		})
	}
	return targets
}

// available reports, without taking a half-open probe slot, whether a target
// could be called now.
func (r *Router) available(t *target) bool {
	return t.up.health.ok() && t.breaker.State() != StateOpen
}
