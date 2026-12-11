package gateway

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"sync"
	"time"
)

// LoginAttempt is the short-lived state of one login or logout flow. It is
// kept in memory only: the gateway has no database, and losing an in-flight
// flow on restart is acceptable (the user simply retries).
type LoginAttempt struct {
	State        string
	Nonce        string
	CodeVerifier string
	// LoopbackPort is non-zero for the desktop flow: the callback redirects to
	// http://127.0.0.1:<port>/callback with the gateway session token.
	LoopbackPort int
	// LoopbackState is the CLI-generated value that authorizes that callback to
	// store the token. It is not the OIDC state used between gateway and IdP.
	LoopbackState string
	// Logout distinguishes end-session callbacks from login callbacks so a state
	// issued for one flow can never be redeemed by the other.
	Logout bool
	// LogoutURL is the provider URL held only in memory until the browser
	// redirect. It contains the ID-token hint and must never be logged or returned
	// to the CLI.
	LogoutURL string
	CreatedAt time.Time
}

// AttemptStore holds in-flight login and logout attempts with bounded size and
// TTL. It is a deliberate, small in-memory cache: losing it only aborts flows in
// progress.
type AttemptStore struct {
	mu       sync.Mutex
	attempts map[string]*LoginAttempt
	consumed map[string]time.Time
	ttl      time.Duration
	maxItems int
	now      func() time.Time
}

// NewAttemptStore builds an attempt store. A 10-minute TTL comfortably exceeds
// a ProConnect login with a second factor or a browser logout.
func NewAttemptStore(ttl time.Duration, maxItems int, now func() time.Time) *AttemptStore {
	if ttl <= 0 {
		ttl = 10 * time.Minute
	}
	if maxItems <= 0 {
		maxItems = 4096
	}
	if now == nil {
		now = time.Now
	}
	return &AttemptStore{attempts: make(map[string]*LoginAttempt), ttl: ttl, maxItems: maxItems, now: now}
}

// Put stores an attempt keyed by its state value, evicting expired entries and
// refusing to grow without bound.
func (a *AttemptStore) Put(attempt *LoginAttempt) error {
	if attempt == nil || attempt.State == "" {
		return errors.New("a login attempt requires a state value")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.evictExpiredLocked()
	if len(a.attempts) >= a.maxItems {
		return errors.New("too many logins in progress; try again soon")
	}
	attempt.CreatedAt = a.now().UTC()
	a.attempts[attempt.State] = attempt
	return nil
}

// Take removes and returns the attempt for state, so a state value is usable
// exactly once (CSRF and replay protection). It also sweeps expired entries.
func (a *AttemptStore) Take(state string) (*LoginAttempt, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.evictExpiredLocked()
	attempt, ok := a.attempts[state]
	if !ok {
		return nil, false
	}
	delete(a.attempts, state)
	return attempt, true
}

// Peek returns an outstanding attempt without consuming it. The opaque browser
// redirect uses this before the final callback consumes the state with Take.
func (a *AttemptStore) Peek(state string) (*LoginAttempt, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.evictExpiredLocked()
	attempt, ok := a.attempts[state]
	return attempt, ok
}

// ConsumeOnce records that key has been redeemed, returning false when it was
// already used. It is the replay guard for single-use login tickets.
//
// The record lives in memory, so it is per-instance: two gateway replicas behind
// a load balancer would each keep their own set. That is acceptable while the
// service runs as a single container, and closing it fully requires a shared
// store. The blast radius is bounded either way, because a ticket is a
// short-lived bearer for an identity ProConnect already authenticated, and a
// second redemption yields the same subject rather than new access.
func (a *AttemptStore) ConsumeOnce(key string, ttl time.Duration) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.evictExpiredLocked()
	if a.consumed == nil {
		a.consumed = make(map[string]time.Time)
	}
	now := a.now().UTC()
	if expiry, ok := a.consumed[key]; ok && now.Before(expiry) {
		return false
	}
	if len(a.consumed) >= a.maxItems*8 {
		for k, expiry := range a.consumed {
			if !now.Before(expiry) {
				delete(a.consumed, k)
			}
		}
	}
	a.consumed[key] = now.Add(ttl)
	return true
}

func (a *AttemptStore) evictExpiredLocked() {
	cutoff := a.now().Add(-a.ttl)
	for state, attempt := range a.attempts {
		if attempt.CreatedAt.Before(cutoff) {
			delete(a.attempts, state)
		}
	}
}

// RateLimiter is a fixed-window limiter keyed by an arbitrary string (client
// IP or verified subject). It bounds request volume on a public endpoint
// without any external dependency.
type RateLimiter struct {
	mu      sync.Mutex
	buckets map[string]*rateBucket
	limit   int
	window  time.Duration
	now     func() time.Time
	maxKeys int
}

type rateBucket struct {
	count   int
	resetAt time.Time
}

// NewRateLimiter builds a limiter allowing limit requests per window per key.
func NewRateLimiter(limit int, window time.Duration, maxKeys int, now func() time.Time) *RateLimiter {
	if limit <= 0 {
		limit = 60
	}
	if window <= 0 {
		window = time.Minute
	}
	if maxKeys <= 0 {
		maxKeys = 8192
	}
	if now == nil {
		now = time.Now
	}
	return &RateLimiter{buckets: make(map[string]*rateBucket), limit: limit, window: window, maxKeys: maxKeys, now: now}
}

// Allow reports whether the key may proceed and, when it may not, how long to
// wait before retrying.
func (r *RateLimiter) Allow(key string) (bool, time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	bucket, ok := r.buckets[key]
	if !ok || !now.Before(bucket.resetAt) {
		if !ok && len(r.buckets) >= r.maxKeys {
			r.sweepLocked(now)
			if len(r.buckets) >= r.maxKeys {
				// Evict one unthrottled bucket (lowest count, then earliest reset)
				// so high-churn one-shot traffic cannot lock out legitimate callers,
				// while preserving active rate-limit bans and strictly bounding memory.
				if victim, found := r.evictableVictimLocked(); found {
					delete(r.buckets, victim)
				} else {
					// Every slot holds an actively throttled key: fail closed.
					return false, r.earliestRetryLocked(now)
				}
			}
		}
		r.buckets[key] = &rateBucket{count: 1, resetAt: now.Add(r.window)}
		return true, 0
	}
	if bucket.count >= r.limit {
		return false, bucket.resetAt.Sub(now)
	}
	bucket.count++
	return true, 0
}

func (r *RateLimiter) evictableVictimLocked() (string, bool) {
	var (
		victimKey   string
		victimCount int
		victimReset time.Time
		found       bool
	)
	for key, bucket := range r.buckets {
		if bucket.count >= r.limit {
			continue
		}
		if !found ||
			bucket.count < victimCount ||
			(bucket.count == victimCount && bucket.resetAt.Before(victimReset)) ||
			(bucket.count == victimCount && bucket.resetAt.Equal(victimReset) && key < victimKey) {
			victimKey = key
			victimCount = bucket.count
			victimReset = bucket.resetAt
			found = true
		}
	}
	return victimKey, found
}

func (r *RateLimiter) earliestRetryLocked(now time.Time) time.Duration {
	minRetry := r.window
	for _, bucket := range r.buckets {
		if d := bucket.resetAt.Sub(now); d > 0 && d < minRetry {
			minRetry = d
		}
	}
	return minRetry
}

func (r *RateLimiter) sweepLocked(now time.Time) {
	for key, bucket := range r.buckets {
		if !now.Before(bucket.resetAt) {
			delete(r.buckets, key)
		}
	}
}

// hashPrefix returns a short, non-reversible digest used to build opaque
// identifiers from user-supplied values without storing the value itself.
func hashPrefix(value string) string {
	sum := sha256.Sum256([]byte(value))
	return base64.RawURLEncoding.EncodeToString(sum[:12])
}
