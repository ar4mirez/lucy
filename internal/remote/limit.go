package remote

import (
	"sync"
	"time"
)

// Rate limits (LUCY-SEC-006).
const (
	// DeviceRate and DeviceBurst bound each paired device's calls: a steady rate and a burst.
	DeviceRate  = 10 // calls a second
	DeviceBurst = 50
	// FailRate and FailBurst bound the failed authentications from one address: a burst, then
	// one a minute.
	FailRate  = 1.0 / 60
	FailBurst = 10
	// maxKeys bounds the keys a Limiter tracks; the least recently used is dropped first.
	maxKeys = 4096
)

// Limiter is a token bucket per key: each key may take burst tokens at once and earns rate a
// second after that.
type Limiter struct {
	rate, burst float64
	now         func() time.Time
	mu          sync.Mutex
	buckets     map[string]*bucket
}

type bucket struct {
	tokens float64
	last   time.Time
}

// NewLimiter returns a Limiter; now is time.Now when nil.
func NewLimiter(rate, burst float64, now func() time.Time) *Limiter {
	if now == nil {
		now = time.Now
	}
	return &Limiter{rate: rate, burst: burst, now: now, buckets: map[string]*bucket{}}
}

// Allow takes a token for key, reporting whether there was one.
func (l *Limiter) Allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.take(key, true)
}

// Blocked reports whether key has no token left, without taking one.
func (l *Limiter) Blocked(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return !l.take(key, false)
}

func (l *Limiter) take(key string, spend bool) bool {
	now := l.now()
	b, ok := l.buckets[key]
	if !ok {
		if len(l.buckets) >= maxKeys {
			l.evict()
		}
		b = &bucket{tokens: l.burst, last: now}
		l.buckets[key] = b
	}
	b.tokens = min(l.burst, b.tokens+now.Sub(b.last).Seconds()*l.rate)
	b.last = now
	if b.tokens < 1 {
		return false
	}
	if spend {
		b.tokens--
	}
	return true
}

// evict drops the least recently used key.
func (l *Limiter) evict() {
	var oldest string
	var at time.Time
	for k, b := range l.buckets {
		if oldest == "" || b.last.Before(at) {
			oldest, at = k, b.last
		}
	}
	delete(l.buckets, oldest)
}
