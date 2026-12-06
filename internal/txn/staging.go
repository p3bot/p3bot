package txn

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/p3bot/x/clikit/filelock"
)

const (
	// stagingPrefix starts every staging directory's name, so a sweep finds
	// them and nothing else.
	stagingPrefix = ".p3bot-staging-"
	// stagingLock is held by the run that owns a staging directory, from
	// creation until removal. The kernel drops it when that run dies, which
	// is how a sweep tells a live run's staging from a dead one's.
	stagingLock = ".lock"
)

// staging is a directory a run builds or copies binaries into, inside the
// target directory so every rename stays on one filesystem.
type staging struct {
	dir  string
	lock *filelock.Lock
}

// newStaging creates a staging directory in dir and takes its lock. Call it
// under the state lock, so a sweep never sees the directory unlocked.
func newStaging(dir string) (*staging, error) {
	d, err := os.MkdirTemp(dir, stagingPrefix)
	if err != nil {
		return nil, dirErr(dir, err)
	}
	l, ok, err := filelock.TryAcquire(filepath.Join(d, stagingLock))
	if err != nil || !ok {
		_ = os.RemoveAll(d)
		if err == nil {
			err = fmt.Errorf("the lock of new staging directory %s is already held", d)
		}
		return nil, dirErr(dir, err)
	}
	return &staging{dir: d, lock: l}, nil
}

// remove deletes the directory, then releases its lock.
func (s *staging) remove(log *slog.Logger) {
	if err := os.RemoveAll(s.dir); err != nil {
		log.Debug("staging not removed", "dir", s.dir, "error", err)
	}
	release(s.lock, log)
}
