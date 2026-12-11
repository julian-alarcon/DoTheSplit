package service

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestBackoffSchedule pins the outbox retry schedule: 1m, 5m, 15m, 1h, then
// 6h for anything past the fourth retry.
func TestBackoffSchedule(t *testing.T) {
	cases := []struct {
		attempts int16
		want     time.Duration
	}{
		{1, time.Minute},
		{2, 5 * time.Minute},
		{3, 15 * time.Minute},
		{4, time.Hour},
		{5, 6 * time.Hour},
		{6, 6 * time.Hour},
	}
	for _, tc := range cases {
		require.Equal(t, tc.want, backoff(tc.attempts), "attempts=%d", tc.attempts)
	}
}
