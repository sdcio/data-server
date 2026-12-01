package types

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

func fastLockRetry() LockRetryPolicy {
	return LockRetryPolicy{Budget: 200 * time.Millisecond, InitialBackoff: time.Millisecond, MaxBackoff: 5 * time.Millisecond}
}

func TestLockRetryPolicy_Do(t *testing.T) {
	locked := fmt.Errorf("%w: held by session 42", ErrDeviceLocked)

	t.Run("success on first attempt", func(t *testing.T) {
		calls := 0
		err := fastLockRetry().Do(context.Background(), func() error { calls++; return nil })
		if err != nil || calls != 1 {
			t.Fatalf("err = %v, calls = %d; want nil, 1", err, calls)
		}
	})

	t.Run("other error returns immediately", func(t *testing.T) {
		boom := errors.New("boom")
		calls := 0
		err := fastLockRetry().Do(context.Background(), func() error { calls++; return boom })
		if !errors.Is(err, boom) || calls != 1 {
			t.Fatalf("err = %v, calls = %d; want boom, 1", err, calls)
		}
	})

	t.Run("lock released within budget succeeds", func(t *testing.T) {
		calls := 0
		err := fastLockRetry().Do(context.Background(), func() error {
			calls++
			if calls < 3 {
				return locked
			}
			return nil
		})
		if err != nil || calls != 3 {
			t.Fatalf("err = %v, calls = %d; want nil, 3", err, calls)
		}
	})

	t.Run("lock held beyond budget returns the last lock error", func(t *testing.T) {
		calls := 0
		err := fastLockRetry().Do(context.Background(), func() error { calls++; return locked })
		if !errors.Is(err, ErrDeviceLocked) {
			t.Fatalf("err = %v, want ErrDeviceLocked", err)
		}
		if calls < 2 {
			t.Errorf("calls = %d, want retries within the budget", calls)
		}
	})

	t.Run("cancelled context stops waiting", func(t *testing.T) {
		p := LockRetryPolicy{Budget: time.Minute, InitialBackoff: time.Minute, MaxBackoff: time.Minute}
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		start := time.Now()
		err := p.Do(ctx, func() error { return locked })
		if !errors.Is(err, ErrDeviceLocked) {
			t.Fatalf("err = %v, want ErrDeviceLocked", err)
		}
		if elapsed := time.Since(start); elapsed > 5*time.Second {
			t.Errorf("Do returned after %s, want it to stop on context cancellation", elapsed)
		}
	})

	t.Run("zero fields fall back to defaults", func(t *testing.T) {
		got := LockRetryPolicy{Budget: time.Second}.withDefaults()
		want := LockRetryPolicy{Budget: time.Second, InitialBackoff: DefaultLockRetry.InitialBackoff, MaxBackoff: DefaultLockRetry.MaxBackoff}
		if got != want {
			t.Errorf("withDefaults() = %+v, want %+v", got, want)
		}
	})
}
