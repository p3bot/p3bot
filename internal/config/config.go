// Package config resolves p3bot's directories and the settings in config.cue.
package config

import (
	_ "embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/cuecontext"
	cueerrors "cuelang.org/go/cue/errors"

	"github.com/p3bot/x/clikit/duration"
	"github.com/p3bot/x/clikit/fault"
	"github.com/p3bot/x/clikit/xdg"
)

// Name is the CLI name: it names the directory tiers and, through clikit,
// the P3BOT_* environment variables.
const Name = "p3bot"

// BinDirEnv overrides the bin dir ahead of config.cue. Empty counts as unset.
const BinDirEnv = "P3BOT_BIN_DIR"

// DefaultVersionCacheTTL applies when config.cue does not set version_cache_ttl.
const DefaultVersionCacheTTL = time.Hour

// Bin dir sources other than a config file path.
const (
	SourceDefault = "default"
	SourceEnv     = BinDirEnv
)

//go:embed schema.cue
var schemaSrc []byte

// Dirs holds the absolute directories p3bot uses. Nothing here is created by
// resolution.
type Dirs struct {
	Bin    string
	Config string
	Data   string
	State  string
	Cache  string
}

// Config is the resolved configuration.
type Config struct {
	Dirs Dirs
	// BinSource names where Dirs.Bin came from: SourceDefault, SourceEnv, or
	// the config file path.
	BinSource       string
	File            string
	VersionCacheTTL time.Duration
}

type fileConfig struct {
	BinDir          *string `json:"bin_dir"`
	VersionCacheTTL *string `json:"version_cache_ttl"`
}

type problem struct {
	message string
	fix     string
}

type resolver struct {
	env      xdg.Env
	home     string
	homeErr  error
	homeRead bool
	problems []problem
}

func (r *resolver) fail(message, fix string) {
	for _, p := range r.problems {
		if p.message == message {
			return
		}
	}
	r.problems = append(r.problems, problem{message, fix})
}

func (r *resolver) getenv(key string) string {
	if r.env.Getenv == nil {
		return ""
	}
	return r.env.Getenv(key)
}

// homeDir returns the absolute home directory from the same source xdg reads,
// so the bin dir and the tiers never disagree about it.
func (r *resolver) homeDir() (string, error) {
	if !r.homeRead {
		r.homeRead = true
		r.home, r.homeErr = "", errors.New("home directory is unknown")
		if r.env.HomeDir != nil {
			r.home, r.homeErr = r.env.HomeDir()
		}
		if r.homeErr == nil && !filepath.IsAbs(r.home) {
			r.homeErr = fmt.Errorf("home directory %q is not an absolute path", r.home)
		}
		if r.homeErr == nil {
			r.home = filepath.Clean(r.home)
		}
	}
	return r.home, r.homeErr
}

// tierDir records a failed tier's own message and fix, which name the XDG
// variable that would resolve it.
func (r *resolver) tierDir(get func() (string, error)) string {
	dir, err := get()
	if err != nil {
		r.fail(err.Error(), fault.Payload(err).Fix)
	}
	return dir
}

// binDir validates a bin dir value from source: an absolute path, or one
// starting with ~/ that expands against the home directory. setting names
// what the user edits to change it.
func (r *resolver) binDir(value, source, setting string) string {
	switch {
	case filepath.IsAbs(value):
		return filepath.Clean(value)
	case strings.HasPrefix(value, "~/"):
		home, err := r.homeDir()
		if err != nil {
			r.fail(fmt.Sprintf("cannot expand bin dir %q from %s: %v", value, source, err),
				"set HOME to your home directory, or set "+setting+" to an absolute path")
			return ""
		}
		return filepath.Join(home, value[2:])
	default:
		fix := "set " + setting + " to an absolute path or a ~/ path"
		if source == BinDirEnv {
			// Unset, the bin dir comes from config.cue or the default.
			fix += ", or unset it"
		}
		r.fail(fmt.Sprintf("bin dir %q from %s is not an absolute path or a ~/ path", value, source), fix)
		return ""
	}
}

// Resolve returns the configuration for env. Every problem found is reported
// in one CONFIG_INVALID error. A missing config.cue is not a problem.
func Resolve(env xdg.Env) (Config, error) {
	dirs, err := xdg.New(Name, env)
	if err != nil {
		return Config{}, err
	}
	r := &resolver{env: env}
	var c Config
	c.Dirs.Config = r.tierDir(dirs.Config)
	c.Dirs.Data = r.tierDir(dirs.Data)
	c.Dirs.State = r.tierDir(dirs.State)
	c.Dirs.Cache = r.tierDir(dirs.Cache)

	var file fileConfig
	if c.Dirs.Config != "" {
		c.File = filepath.Join(c.Dirs.Config, "config.cue")
		if err := load(c.File, &file); err != nil {
			r.fail(err.Error(), "correct or remove "+c.File)
			file = fileConfig{}
		}
	}

	// The file's bin_dir is checked even when overridden, so the file is valid
	// or not regardless of the environment it is read in.
	var fileBin string
	if file.BinDir != nil {
		fileBin = r.binDir(*file.BinDir, c.File, "bin_dir in "+c.File)
	}
	switch v := r.getenv(BinDirEnv); {
	case v != "":
		c.BinSource = SourceEnv
		c.Dirs.Bin = r.binDir(v, BinDirEnv, BinDirEnv)
	case file.BinDir != nil:
		c.BinSource = c.File
		c.Dirs.Bin = fileBin
	default:
		c.BinSource = SourceDefault
		if home, err := r.homeDir(); err != nil {
			r.fail("cannot locate the bin directory: "+err.Error(),
				"set HOME to your home directory, or set "+BinDirEnv+" to an absolute path")
		} else {
			c.Dirs.Bin = filepath.Join(home, ".local", "bin")
		}
	}

	c.VersionCacheTTL = DefaultVersionCacheTTL
	if file.VersionCacheTTL != nil {
		ttl, err := duration.Parse(*file.VersionCacheTTL)
		if err != nil {
			r.fail(fmt.Sprintf("version_cache_ttl in %s: %v", c.File, err), "set version_cache_ttl in "+c.File+" to a duration such as 1h, or remove it")
		}
		c.VersionCacheTTL = ttl
	}

	if len(r.problems) > 0 {
		msgs := make([]string, len(r.problems))
		var fixes []string
		for i, p := range r.problems {
			msgs[i] = p.message
			if !slices.Contains(fixes, p.fix) {
				fixes = append(fixes, p.fix)
			}
		}
		return Config{}, fault.New(fault.CodeConfigInvalid, strings.Join(msgs, "; "), strings.Join(fixes, "; "))
	}
	return c, nil
}

// load decodes path into out. A missing file leaves out unset; any other read
// failure is an error, because guessing past an unreadable file could install
// somewhere the user did not choose.
func load(path string, out *fileConfig) error {
	src, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	ctx := cuecontext.New()
	schema := ctx.CompileBytes(schemaSrc).LookupPath(cue.ParsePath("#Config"))
	v := schema.Unify(ctx.CompileBytes(src, cue.Filename(path)))
	if err := v.Validate(cue.Concrete(true)); err != nil {
		return errors.New(describe(path, err))
	}
	if err := v.Decode(out); err != nil {
		return errors.New(describe(path, err))
	}
	return nil
}

// describe renders CUE errors as "path:line:col: field: message", locating
// each in the user's file rather than the embedded schema.
func describe(path string, err error) string {
	var parts []string
	for _, e := range cueerrors.Errors(err) {
		loc := path
		for _, pos := range cueerrors.Positions(e) {
			if pos.Filename() == path {
				loc = fmt.Sprintf("%s:%d:%d", path, pos.Line(), pos.Column())
				break
			}
		}
		format, args := e.Msg()
		msg := fmt.Sprintf(format, args...)
		if field := strings.Join(slices.DeleteFunc(e.Path(), func(s string) bool { return s == "#Config" }), "."); field != "" {
			msg = field + ": " + msg
		}
		parts = append(parts, loc+": "+strings.Join(strings.Fields(msg), " "))
	}
	return strings.Join(parts, "; ")
}
