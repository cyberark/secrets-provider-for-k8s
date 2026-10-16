package utils

import (
	"time"

	"github.com/cenkalti/backoff"
)

// LimitedBackOff is a backoff policy that always returns the same backoff delay, for a limited number of times.
// This is an expansion of the constant backoff policy, which is unlimited.
// It implements the BackOff interface from backoff package.
type LimitedBackOff struct {
	Interval   time.Duration
	RetryLimit int
	retryCount int
}

func (b *LimitedBackOff) RetryCount() int {
	return b.retryCount
}

func NewLimitedBackOff(duration time.Duration, retryLimit int) *LimitedBackOff {
	return &LimitedBackOff{
		Interval:   duration,
		RetryLimit: retryLimit,
		retryCount: 0,
	}
}

func (b *LimitedBackOff) Reset() {
	b.retryCount = 0
}

func (b *LimitedBackOff) NextBackOff() time.Duration {
	if b.RetryLimit >= 0 && b.retryCount >= b.RetryLimit {
		return backoff.Stop
	}

	b.retryCount++
	return b.Interval
}
