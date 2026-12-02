//go:build unit

package service

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/pquerna/otp/totp"
)

type totpAttemptCacheStub struct {
	TotpCache
	mu       sync.Mutex
	attempts int
	incErr   error
}

func (c *totpAttemptCacheStub) IncrementVerifyAttempts(context.Context, int64) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.incErr != nil {
		return 0, c.incErr
	}
	c.attempts++
	return c.attempts, nil
}

func (c *totpAttemptCacheStub) GetVerifyAttempts(context.Context, int64) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.attempts, nil
}

func (c *totpAttemptCacheStub) ClearVerifyAttempts(context.Context, int64) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.attempts = 0
	return nil
}

type plainSecretEncryptor struct{}

func (plainSecretEncryptor) Encrypt(s string) (string, error) { return s, nil }
func (plainSecretEncryptor) Decrypt(s string) (string, error) { return s, nil }

func newTotpAttemptService(t *testing.T, cache *totpAttemptCacheStub) (*TotpService, string) {
	t.Helper()
	key, err := totp.Generate(totp.GenerateOpts{Issuer: "test", AccountName: "admin@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	secret := key.Secret()
	user := &User{ID: 1, TotpEnabled: true, TotpSecretEncrypted: &secret}
	return NewTotpService(&totpVMUserRepoStub{user: user}, plainSecretEncryptor{}, cache, nil, nil, nil), secret
}

func TestTotpVerifyCodeParallelGuessesAreBounded(t *testing.T) {
	cache := &totpAttemptCacheStub{}
	svc, _ := newTotpAttemptService(t, cache)

	var wg sync.WaitGroup
	var mu sync.Mutex
	checked := 0
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := svc.VerifyCode(context.Background(), 1, "000000")
			if errors.Is(err, ErrTotpInvalidCode) {
				mu.Lock()
				checked++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if checked > maxTotpAttempts {
		t.Fatalf("%d parallel guesses were checked, limit is %d", checked, maxTotpAttempts)
	}
}

func TestTotpVerifyCodeFailsClosedWithoutCounter(t *testing.T) {
	cache := &totpAttemptCacheStub{incErr: errors.New("redis down")}
	svc, secret := newTotpAttemptService(t, cache)
	code, err := totp.GenerateCode(secret, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.VerifyCode(context.Background(), 1, code); err == nil {
		t.Fatal("verification should fail when the attempt counter is unavailable")
	}
}

func TestTotpVerifyCodeAcceptsValidCodeAndClears(t *testing.T) {
	cache := &totpAttemptCacheStub{}
	svc, secret := newTotpAttemptService(t, cache)
	_ = svc.VerifyCode(context.Background(), 1, "000000")
	code, err := totp.GenerateCode(secret, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.VerifyCode(context.Background(), 1, code); err != nil {
		t.Fatalf("valid code rejected: %v", err)
	}
	if cache.attempts != 0 {
		t.Fatalf("attempts not cleared: %d", cache.attempts)
	}
}
