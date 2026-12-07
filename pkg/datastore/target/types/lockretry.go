package types

import (
	"context"
	"errors"
	"math/rand/v2"
	"time"

	logf "github.com/sdcio/logger"
)

// LockRetryPolicy bounds how long a target waits for another session or
// management entity to release the device datastore lock. Zero fields fall
// back to DefaultLockRetry.
type LockRetryPolicy struct {
	Budget         time.Duration
	InitialBackoff time.Duration
	MaxBackoff     time.Duration
}

// DefaultLockRetry covers short-lived device locks such as a gNMI Set or CLI
// commit by another client. The calling transaction keeps the datastore locked
// meanwhile, so the budget stays small.
var DefaultLockRetry = LockRetryPolicy{
	Budget:         5 * time.Second,
	InitialBackoff: 100 * time.Millisecond,
	MaxBackoff:     time.Second,
}

func (p LockRetryPolicy) withDefaults() LockRetryPolicy {
	if p.Budget <= 0 {
		p.Budget = DefaultLockRetry.Budget
	}
	if p.InitialBackoff <= 0 {
		p.InitialBackoff = DefaultLockRetry.InitialBackoff
	}
	if p.MaxBackoff <= 0 {
		p.MaxBackoff = DefaultLockRetry.MaxBackoff
	}
	return p
}

// Do runs call, retrying with jittered exponential backoff while it fails
// with ErrDeviceLocked. It returns the last ErrDeviceLocked once the budget is
// spent or ctx is done, and any other result of call immediately. call must be
// safe to repeat after a lock-denied failure, i.e. the device applied nothing.
func (p LockRetryPolicy) Do(ctx context.Context, call func() error) error {
	p = p.withDefaults()
	deadline := time.Now().Add(p.Budget)
	backoff := p.InitialBackoff
	for {
		err := call()
		if err == nil || !errors.Is(err, ErrDeviceLocked) {
			return err
		}
		wait := backoff/2 + rand.N(backoff/2+1)
		if time.Now().Add(wait).After(deadline) {
			return err
		}
		logf.FromContext(ctx).V(logf.VDebug).Info("device datastore locked by another entity, retrying", "backoff", wait, "error", err.Error())
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return err
		case <-timer.C:
		}
		backoff = min(2*backoff, p.MaxBackoff)
	}
}
