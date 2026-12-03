package websession

import (
	"sync"
	"time"
)

// defaultLimiterKeys bounds the number of buckets a Limiter keeps.
const defaultLimiterKeys = 4096

// Limiter is a token-bucket rate limiter keyed by an arbitrary string
// (typically a session id or a remote IP). It is safe for concurrent use.
//
// Each key owns a bucket holding up to burst tokens that refills at rate
// tokens per second. The bucket table is bounded. When it is full, buckets
// that have completely refilled are dropped; if none has, the bucket that
// was used least recently is evicted to make room. A new key is therefore
// never refused because of other keys. The price is that an evicted key
// starts over with a full bucket, which only matters to a caller that
// controls more keys than the table holds; keep keys that an attacker can
// mint cheaply (anonymous addresses) in a Limiter of their own so they
// cannot push session keys out, as RateLimit does.
type Limiter struct {
	mu      sync.Mutex
	rate    float64
	burst   float64
	now     func() time.Time
	buckets map[string]*bucket
	maxKeys int
}

type bucket struct {
	tokens float64
	last   time.Time // last refill
	used   time.Time // last AllowN, for eviction
}

// NewLimiter returns a limiter allowing perSecond events per second with the
// given burst per key. A nil clock means time.Now. A burst below 1 is raised
// to 1; a non-positive rate means buckets never refill.
func NewLimiter(perSecond float64, burst int, clock func() time.Time) *Limiter {
	if clock == nil {
		clock = time.Now
	}
	if burst < 1 {
		burst = 1
	}
	if perSecond < 0 {
		perSecond = 0
	}
	return &Limiter{
		rate:    perSecond,
		burst:   float64(burst),
		now:     clock,
		buckets: map[string]*bucket{},
		maxKeys: defaultLimiterKeys,
	}
}

// Allow consumes one token for key and reports whether it was available.
func (l *Limiter) Allow(key string) bool { return l.AllowN(key, 1) }

// AllowN consumes n tokens for key, or none at all if fewer are available.
func (l *Limiter) AllowN(key string, n int) bool {
	if n <= 0 {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	b := l.buckets[key]
	if b == nil {
		if len(l.buckets) >= l.maxKeys {
			l.makeRoomLocked(now)
		}
		b = &bucket{tokens: l.burst, last: now}
		l.buckets[key] = b
	}
	b.used = now
	l.refillLocked(b, now)
	if b.tokens < float64(n) {
		return false
	}
	b.tokens -= float64(n)
	return true
}

// RetryAfter reports how long key has to wait before one token is available.
// It returns 0 when a token is available now.
func (l *Limiter) RetryAfter(key string) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.buckets[key]
	if b == nil {
		return 0
	}
	l.refillLocked(b, l.now())
	if b.tokens >= 1 {
		return 0
	}
	if l.rate <= 0 {
		return time.Hour
	}
	return time.Duration((1 - b.tokens) / l.rate * float64(time.Second))
}

// Forget drops the bucket of key (for example when its session is revoked).
func (l *Limiter) Forget(key string) {
	l.mu.Lock()
	delete(l.buckets, key)
	l.mu.Unlock()
}

// Len reports the number of tracked keys.
func (l *Limiter) Len() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.buckets)
}

func (l *Limiter) refillLocked(b *bucket, now time.Time) {
	if elapsed := now.Sub(b.last); elapsed > 0 {
		b.tokens += elapsed.Seconds() * l.rate
		if b.tokens > l.burst {
			b.tokens = l.burst
		}
		b.last = now
	}
}

// makeRoomLocked frees at least one slot of a full table: every bucket that
// has refilled completely goes, and if there is none the least recently
// used bucket does.
func (l *Limiter) makeRoomLocked(now time.Time) {
	var oldestKey string
	var oldest time.Time
	first := true
	for k, b := range l.buckets {
		l.refillLocked(b, now)
		if b.tokens >= l.burst {
			delete(l.buckets, k)
			continue
		}
		if first || b.used.Before(oldest) || (b.used.Equal(oldest) && k < oldestKey) {
			oldestKey, oldest, first = k, b.used, false
		}
	}
	if len(l.buckets) >= l.maxKeys && !first {
		delete(l.buckets, oldestKey)
	}
}

// maxFailKeys bounds the per-source table of a failTracker.
const maxFailKeys = 1024

// failTracker counts failed secret guesses per source and, optionally,
// globally, and locks the offender (or everyone) out once a budget is
// exhausted. It is not concurrency-safe on its own; the Manager mutex guards
// it.
type failTracker struct {
	perKeyMax int
	globalMax int // 0 disables the global budget
	window    time.Duration
	lockout   time.Duration
	maxKeys   int
	keys      map[string]*failState
	global    failState
}

type failState struct {
	failures    int
	windowStart time.Time
	lockedUntil time.Time
}

func newFailTracker(perKeyMax, globalMax int, window, lockout time.Duration) *failTracker {
	return &failTracker{perKeyMax: perKeyMax, globalMax: globalMax, window: window, lockout: lockout, maxKeys: maxFailKeys, keys: map[string]*failState{}}
}

// blocked returns how long key still has to wait, or 0 when it may try.
func (f *failTracker) blocked(key string, now time.Time) time.Duration {
	var wait time.Duration
	if f.globalMax > 0 {
		wait = f.global.lockedUntil.Sub(now)
	}
	if st := f.keys[key]; st != nil {
		if w := st.lockedUntil.Sub(now); w > wait {
			wait = w
		}
	}
	if wait < 0 {
		return 0
	}
	return wait
}

// fail records one failed guess from key. It reports whether this failure
// tripped the global lockout.
func (f *failTracker) fail(key string, now time.Time) (globalTripped bool) {
	st := f.keys[key]
	if st == nil {
		if len(f.keys) >= f.maxKeys {
			f.makeRoomLocked(now)
		}
		st = &failState{}
		f.keys[key] = st
	}
	if f.bump(st, f.perKeyMax, now) {
		st.lockedUntil = now.Add(f.lockout)
	}
	if f.globalMax > 0 && f.bump(&f.global, f.globalMax, now) {
		f.global.lockedUntil = now.Add(f.lockout)
		return true
	}
	return false
}

// makeRoomLocked frees at least one slot of a full table, so that a failure
// is always counted against its source: stale entries go first, and if there
// is none the entry whose lockout ends first (never locked sorts first) and,
// among those, whose window is oldest is evicted.
func (f *failTracker) makeRoomLocked(now time.Time) {
	var victim string
	var vs *failState
	for k, s := range f.keys {
		if !now.Before(s.lockedUntil) && now.Sub(s.windowStart) >= f.window {
			delete(f.keys, k)
			continue
		}
		if vs == nil || s.lockedUntil.Before(vs.lockedUntil) ||
			(s.lockedUntil.Equal(vs.lockedUntil) && (s.windowStart.Before(vs.windowStart) ||
				(s.windowStart.Equal(vs.windowStart) && k < victim))) {
			victim, vs = k, s
		}
	}
	if len(f.keys) >= f.maxKeys && vs != nil {
		delete(f.keys, victim)
	}
}

func (f *failTracker) bump(st *failState, max int, now time.Time) bool {
	if st.failures == 0 || now.Sub(st.windowStart) >= f.window {
		st.failures = 0
		st.windowStart = now
	}
	st.failures++
	if st.failures >= max {
		st.failures = 0
		return true
	}
	return false
}

// succeed clears the per-key state after a correct guess.
func (f *failTracker) succeed(key string) { delete(f.keys, key) }

// reset clears everything (used when a fresh secret is issued).
func (f *failTracker) reset() {
	f.keys = map[string]*failState{}
	f.global = failState{}
}
