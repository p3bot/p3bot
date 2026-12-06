package record

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"github.com/p3bot/x/clikit/fault"
	"github.com/p3bot/x/clikit/filelock"
	"github.com/p3bot/x/clikit/xdg"

	"github.com/p3bot/p3bot/internal/index"
)

// State is what is on disk for one binary.
type State int

// States of a binary. Every state but StateAbsent and StateUnrecorded has a
// record.
const (
	// StateAbsent has no record and no file at the bin dir path.
	StateAbsent State = iota
	// StateUnrecorded has no record, but a file sits at the bin dir path.
	StateUnrecorded
	// StateOwned has a finished record whose hash the file matches.
	StateOwned
	// StateMissing has a finished record and no file at its path.
	StateMissing
	// StateModified has a finished record and a file that differs from it.
	StateModified
	// StatePending has a change in flight.
	StatePending
)

func (s State) String() string {
	switch s {
	case StateAbsent:
		return "absent"
	case StateUnrecorded:
		return "unrecorded"
	case StateOwned:
		return "owned"
	case StateMissing:
		return "missing"
	case StateModified:
		return "modified"
	case StatePending:
		return "pending"
	}
	return fmt.Sprintf("State(%d)", int(s))
}

// Status is one binary's state on disk.
type Status struct {
	Tool  index.Tool
	State State
	// Record is nil for StateAbsent and StateUnrecorded.
	Record *Record
	// Path is the recorded path, or the bin dir path when there is no record.
	Path string
	// SHA256 is the hash of the file at Path, empty when there is none.
	SHA256 string
}

// Inspect reads tool's record and the file it names, or the file at the bin
// dir path when there is no record. The error is RECORD_INVALID for an
// untrustworthy record, or the failure to read the file: a state that cannot
// be told is never reported as absent.
func (s Store) Inspect(tool index.Tool) (Status, error) {
	r, err := s.Read(tool)
	if err != nil {
		return Status{Tool: tool}, err
	}
	st := Status{Tool: tool, Record: r, Path: filepath.Join(s.BinDir, tool.Name)}
	if r != nil {
		st.Path = r.Path
	}
	sum, exists, err := HashFile(st.Path)
	if err != nil {
		return st, err
	}
	st.SHA256 = sum
	switch {
	case r == nil && exists:
		st.State = StateUnrecorded
	case r == nil:
		st.State = StateAbsent
	case r.Pending != nil:
		st.State = StatePending
	case !exists:
		st.State = StateMissing
	case sum == r.Installed.SHA256:
		st.State = StateOwned
	default:
		st.State = StateModified
	}
	return st, nil
}

// HashFile returns the SHA-256 of the file at path, and whether one exists.
// Anything that is not a regular file, including a directory or a pipe, is
// an error, as is a file that cannot be read. The open is non-blocking so a
// pipe returns instead of waiting for another program to connect to it.
func HashFile(path string) (sum string, exists bool, err error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, readErr(path, err)
	}
	// Read only, so a close error cannot lose data.
	defer func() { _ = f.Close() }()
	if fi, err := f.Stat(); err != nil {
		return "", false, readErr(path, err)
	} else if !fi.Mode().IsRegular() {
		return "", false, fault.CodeConflict.New(path+" is not a regular file",
			"move "+path+" aside; p3bot only manages regular files")
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", false, readErr(path, err)
	}
	return hex.EncodeToString(h.Sum(nil)), true, nil
}

func readErr(path string, err error) error {
	if errors.Is(err, fs.ErrPermission) {
		return fault.CodePermissionDenied.New("cannot read "+path+": "+err.Error(),
			"make "+path+" readable by your user").WithCause(err)
	}
	return fault.CodeUnknown.New("reading "+path+": "+err.Error(), "rerun with --debug for details").WithCause(err)
}

// LockFile is the state lock's file.
func (s Store) LockFile() string { return filepath.Join(s.Dir, "lock") }

// TryLock takes the exclusive state lock if no other run holds it, without
// waiting. ok is false when it is held.
func (s Store) TryLock() (l *filelock.Lock, ok bool, err error) {
	if err := xdg.Ensure(s.Dir); err != nil {
		return nil, false, writeErr(s.LockFile(), err)
	}
	l, ok, err = filelock.TryAcquire(s.LockFile())
	if err != nil {
		return nil, false, writeErr(s.LockFile(), err)
	}
	return l, ok, nil
}

// Lock takes the exclusive state lock, waiting until ctx is done. A done
// ctx returns an error matching ctx's cause, so a timeout or interrupt keeps
// its meaning.
func (s Store) Lock(ctx context.Context) (*filelock.Lock, error) {
	if err := xdg.Ensure(s.Dir); err != nil {
		return nil, writeErr(s.LockFile(), err)
	}
	l, err := filelock.Acquire(ctx, s.LockFile())
	if err != nil && ctx.Err() != nil {
		return nil, fmt.Errorf("waiting for the state lock %s: %w", s.LockFile(), err)
	}
	if err != nil {
		return nil, writeErr(s.LockFile(), err)
	}
	return l, nil
}

// ModifiedError is the CONFLICT for a recorded path whose file is not the
// recorded binary. p3bot never acts on such a file, with or without --force.
func ModifiedError(path string) error {
	return fault.CodeConflict.New(
		fmt.Sprintf("%s is not the binary p3bot installed there: its hash differs from the record", path),
		"p3bot doctor").WithDetails([2]string{"path", path})
}
