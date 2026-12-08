package busy_test

import (
	"context"
	"errors"
	"fmt"
	"syscall"
	"testing"

	"github.com/p3bot/p3bot/internal/busy"
)

func TestRetry(t *testing.T) {
	t.Parallel()
	other := errors.New("exec format error")
	tests := []struct {
		name      string
		busyTimes int
		then      error
		wantRuns  int
		want      error
	}{
		{"succeeds at once", 0, nil, 1, nil},
		{"other error is not retried", 0, other, 1, other},
		{"busy then succeeds", 2, nil, 3, nil},
		{"busy then other error", 1, other, 2, other},
		{"busy every time gives up", busy.Attempts + 3, nil, busy.Attempts, syscall.ETXTBSY},
	}
	for _, tt := range tests {
		runs := 0
		err := busy.Retry(context.Background(), func() error {
			runs++
			if runs <= tt.busyTimes {
				return fmt.Errorf("exec: %w", syscall.ETXTBSY)
			}
			return tt.then
		})
		if runs != tt.wantRuns || !errors.Is(err, tt.want) || (tt.want == nil) != (err == nil) {
			t.Errorf("%s: %d runs, error %v; want %d runs, error %v", tt.name, runs, err, tt.wantRuns, tt.want)
		}
	}
}

func TestRetryStopsWhenDone(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	runs := 0
	err := busy.Retry(ctx, func() error {
		runs++
		cancel()
		return syscall.ETXTBSY
	})
	if runs != 1 || !errors.Is(err, context.Canceled) {
		t.Errorf("%d runs, error %v; want 1 run and the cancellation", runs, err)
	}
}
