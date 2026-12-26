package monitor

import (
	"math/rand/v2"
	"sync"
	"time"
)

// PacerSnapshot is a point-in-time view of a Pacer's state.
type PacerSnapshot struct {
	Current  time.Duration
	Floor    time.Duration
	Ceiling  time.Duration
	OKStreak int
}

// Pacer implements adaptive AIMD polling intervals with bounded jitter.
type Pacer struct {
	mu            sync.Mutex
	floor         time.Duration
	ceiling       time.Duration
	current       time.Duration
	jitterRatio   float64
	stepDownAfter int
	okStreak      int
}

// NewPacer creates a pacer starting at floor and bounded by [floor, ceiling].
func NewPacer(floor, ceiling time.Duration, jitterRatio float64, stepDownAfter int) *Pacer {
	floor, ceiling, stepDownAfter = normalizePacerBounds(floor, ceiling, stepDownAfter)
	return &Pacer{
		floor:         floor,
		ceiling:       ceiling,
		current:       floor,
		jitterRatio:   jitterRatio,
		stepDownAfter: stepDownAfter,
	}
}

// Current returns the unjittered current interval.
func (p *Pacer) Current() time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.current
}

// Snapshot returns the current interval, bounds, and clean streak atomically.
func (p *Pacer) Snapshot() PacerSnapshot {
	p.mu.Lock()
	defer p.mu.Unlock()
	return PacerSnapshot{
		Current:  p.current,
		Floor:    p.floor,
		Ceiling:  p.ceiling,
		OKStreak: p.okStreak,
	}
}

// Update applies new pacing bounds live and clamps the active interval into [floor, ceiling].
func (p *Pacer) Update(floor, ceiling time.Duration, jitterRatio float64, stepDownAfter int) {
	floor, ceiling, stepDownAfter = normalizePacerBounds(floor, ceiling, stepDownAfter)
	p.mu.Lock()
	p.floor = floor
	p.ceiling = ceiling
	p.jitterRatio = jitterRatio
	p.stepDownAfter = stepDownAfter
	if p.current < p.floor {
		p.current = p.floor
	}
	if p.current > p.ceiling {
		p.current = p.ceiling
	}
	p.mu.Unlock()
}

// OnSuccess gradually steps the interval back toward floor after clean streaks.
func (p *Pacer) OnSuccess() time.Duration {
	p.mu.Lock()
	p.okStreak++
	if p.okStreak >= p.stepDownAfter && p.current > p.floor {
		p.okStreak = 0
		next := time.Duration(float64(p.current) * 0.9)
		if next < p.floor {
			next = p.floor
		}
		p.current = next
	}
	wait := p.withJitterLocked(p.current)
	p.mu.Unlock()
	return wait
}

// OnThrottle backs off exponentially, honoring Retry-After when larger. Jitter only ever
// lengthens a wait that the server asked for.
func (p *Pacer) OnThrottle(retryAfter time.Duration) time.Duration {
	p.mu.Lock()
	p.okStreak = 0
	next := p.current * 2
	if next < p.floor {
		next = p.floor
	}
	if next > p.ceiling {
		next = p.ceiling
	}
	p.current = next

	wait := p.current
	if retryAfter > wait {
		wait = retryAfter
	}
	jittered := max(p.withJitterLocked(wait), retryAfter)
	p.mu.Unlock()
	return jittered
}

func (p *Pacer) withJitterLocked(base time.Duration) time.Duration {
	if p.jitterRatio <= 0 || base <= 0 {
		return base
	}
	delta := (rand.Float64()*2 - 1) * p.jitterRatio
	return time.Duration(float64(base) * (1 + delta))
}

func normalizePacerBounds(floor, ceiling time.Duration, stepDownAfter int) (time.Duration, time.Duration, int) {
	if floor <= 0 {
		floor = time.Second
	}
	if ceiling < floor {
		ceiling = floor
	}
	if stepDownAfter <= 0 {
		stepDownAfter = 5
	}
	return floor, ceiling, stepDownAfter
}
