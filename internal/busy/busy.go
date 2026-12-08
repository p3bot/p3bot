// Package busy retries starting a program the kernel refuses with ETXTBSY.
// A binary written a moment ago stays busy while a process forked during the
// write still holds it open for writing, which clears within milliseconds.
package busy

import (
	"context"
	"errors"
	"syscall"
	"time"
)

// Attempts is how many times Retry runs start before giving up.
const Attempts = 5

// step is the wait before the first retry; each later wait is one step
// longer.
const step = 20 * time.Millisecond

// Retry runs start until it fails with anything but ETXTBSY, or Attempts
// runs have failed with it, and returns start's last error. A done ctx ends
// the wait between attempts with ctx's error.
func Retry(ctx context.Context, start func() error) error {
	for attempt := 1; ; attempt++ {
		err := start()
		if !errors.Is(err, syscall.ETXTBSY) || attempt == Attempts {
			return err
		}
		select {
		case <-time.After(time.Duration(attempt) * step):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}
