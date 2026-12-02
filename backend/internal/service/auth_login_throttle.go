package service

import (
	"strings"
	"sync"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

// Per-account login throttling.
//
// The route-level limiter is keyed by client IP, which an attacker can rotate
// (or spoof when forwarded headers are trusted). This counter is keyed by the
// account email only: after loginThrottleMaxFailures wrong passwords within
// loginThrottleWindow, password login for that email is refused until the
// window ends, regardless of where the requests come from. The check runs
// before the password is verified, so a locked account gives no signal about
// whether a guess was right.
const (
	loginThrottleMaxFailures = 10
	loginThrottleWindow      = 15 * time.Minute
)

var ErrTooManyLoginAttempts = infraerrors.TooManyRequests(
	"TOO_MANY_LOGIN_ATTEMPTS",
	"too many failed login attempts for this account, try again later",
)

type loginFailures struct {
	count       int
	first       time.Time
	lockedUntil time.Time
}

type loginThrottle struct {
	mu    sync.Mutex
	byKey map[string]*loginFailures
	now   func() time.Time
}

var accountLoginThrottle = newLoginThrottle()

func newLoginThrottle() *loginThrottle {
	return &loginThrottle{byKey: make(map[string]*loginFailures), now: time.Now}
}

func loginThrottleKey(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

// locked reports whether password login for the email is currently refused.
func (t *loginThrottle) locked(email string) bool {
	key := loginThrottleKey(email)
	t.mu.Lock()
	defer t.mu.Unlock()
	f, ok := t.byKey[key]
	return ok && t.now().Before(f.lockedUntil)
}

// fail records a failed attempt and locks the account once the limit is hit.
func (t *loginThrottle) fail(email string) {
	key := loginThrottleKey(email)
	now := t.now()
	t.mu.Lock()
	defer t.mu.Unlock()
	t.prune(now)
	f, ok := t.byKey[key]
	if !ok || (now.Sub(f.first) > loginThrottleWindow && !now.Before(f.lockedUntil)) {
		f = &loginFailures{first: now}
		t.byKey[key] = f
	}
	f.count++
	if f.count >= loginThrottleMaxFailures {
		f.count = 0
		f.first = now
		f.lockedUntil = now.Add(loginThrottleWindow)
	}
}

// succeed clears the counter after a successful login.
func (t *loginThrottle) succeed(email string) {
	key := loginThrottleKey(email)
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.byKey, key)
}

// prune drops stale entries so spraying random emails cannot grow the map forever.
func (t *loginThrottle) prune(now time.Time) {
	if len(t.byKey) < 10000 {
		return
	}
	for key, f := range t.byKey {
		if now.Sub(f.first) > loginThrottleWindow && !now.Before(f.lockedUntil) {
			delete(t.byKey, key)
		}
	}
}
