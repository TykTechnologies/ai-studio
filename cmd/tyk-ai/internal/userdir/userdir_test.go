package userdir

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRetry(t *testing.T) {
	inUse, other := errors.New("in use"), errors.New("other")
	isInUse := func(err error) bool { return errors.Is(err, inUse) }
	calls := 0
	require.NoError(t, retry(isInUse, func() error {
		if calls++; calls < 4 {
			return inUse
		}
		return nil
	}))
	assert.Equal(t, 4, calls)

	calls = 0
	require.ErrorIs(t, retry(isInUse, func() error { calls++; return other }), other)
	assert.Equal(t, 1, calls, "another error is not tried again")

	start := time.Now()
	require.ErrorIs(t, retry(isInUse, func() error { return inUse }), inUse)
	assert.InDelta(t, busyTime.Seconds(), time.Since(start).Seconds(), 0.5)
}
