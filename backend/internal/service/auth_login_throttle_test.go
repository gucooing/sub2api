package service

import (
	"testing"
	"time"
)

func TestLoginThrottleLocksAccountRegardlessOfSource(t *testing.T) {
	now := time.Date(2026, 12, 2, 4, 0, 0, 0, time.UTC)
	th := newLoginThrottle()
	th.now = func() time.Time { return now }

	for i := 0; i < loginThrottleMaxFailures-1; i++ {
		th.fail(" Admin@Example.com ")
	}
	if th.locked("admin@example.com") {
		t.Fatal("locked before the limit")
	}
	th.fail("admin@example.com")
	if !th.locked("ADMIN@example.com") {
		t.Fatal("not locked at the limit")
	}

	now = now.Add(loginThrottleWindow - time.Second)
	if !th.locked("admin@example.com") {
		t.Fatal("lock ended early")
	}
	now = now.Add(2 * time.Second)
	if th.locked("admin@example.com") {
		t.Fatal("lock did not end")
	}
}

func TestLoginThrottleWindowResetsAndSuccessClears(t *testing.T) {
	now := time.Date(2026, 12, 2, 4, 0, 0, 0, time.UTC)
	th := newLoginThrottle()
	th.now = func() time.Time { return now }

	for i := 0; i < loginThrottleMaxFailures-1; i++ {
		th.fail("user@example.com")
	}
	now = now.Add(loginThrottleWindow + time.Second)
	th.fail("user@example.com")
	if th.locked("user@example.com") {
		t.Fatal("failures outside the window should not count")
	}

	for i := 0; i < loginThrottleMaxFailures-2; i++ {
		th.fail("user@example.com")
	}
	th.succeed("user@example.com")
	th.fail("user@example.com")
	if th.locked("user@example.com") {
		t.Fatal("success should clear the counter")
	}
}
