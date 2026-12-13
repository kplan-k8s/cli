package workspace

// Cache cleanup: entries that no command has used for a while are removed. An entry is
// a directory that is created and used as a whole:
//
//   - a lock workspace, <cache>/<lock hash>/ (the modules of a lock except its package),
//     with its package roots;
//   - a package root in a lock workspace, packages/[<category>/]<name>/<digest>/;
//   - the state of an application, <cache>/run/<hash>/ and <cache>/describe/<hash>/;
//   - leftovers of interrupted commands, <cache>/.staging-*, <cache>/.trash-* and
//     .package-* in a lock workspace.
//
// Each entry records its last use as the modification time of its marker file .used
// (Touch). Only directories named as kplan names them are considered, so that a
// cache directory shared with other files (e.g. KPLAN_CACHEDIR=/tmp) loses nothing else.

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	// ModulesDaysEnv names the environment variable with the days after which unused lock
	// workspaces and package roots are removed; 0 keeps them.
	ModulesDaysEnv = "KPLAN_CACHE_MAX_UNUSED_DAYS"
	// StateDaysEnv names the environment variable with the days after which the unused
	// state of an application (run, describe, package-test) is removed; 0 keeps it.
	StateDaysEnv = "KPLAN_STATE_MAX_UNUSED_DAYS"
	// DefaultModulesDays and DefaultStateDays are the defaults of ModulesDaysEnv and
	// StateDaysEnv.
	DefaultModulesDays = 7
	DefaultStateDays   = 30

	usedMarker = ".used"
	// touchInterval: a marker is written at most once in this interval.
	touchInterval = time.Hour
	// leftoverAge: leftovers of interrupted commands older than this are removed.
	leftoverAge = 24 * time.Hour
	// cleanupInterval: automatic cleanups run at most once in this interval.
	cleanupInterval = 24 * time.Hour
	cleanupStamp    = ".cleanup"
	cleanupLock     = ".cleanup.lock"
	// staleLock: a cleanup lock older than this was left by a cleanup that did not end.
	staleLock = time.Hour
)

var (
	lockHashName  = regexp.MustCompile(`^[0-9a-f]{32}$`)
	stateHashName = regexp.MustCompile(`^[0-9a-f]{16}$`)
)

// Kinds of cache entries.
const (
	KindModules  = "modules"
	KindPackage  = "package"
	KindState    = "state"
	KindLeftover = "leftover"
)

// Touch records the use of the cache entry dir: the modification time of its marker,
// written at most once per hour. It does nothing if dir does not exist; errors are
// ignored, as a missing marker only makes the entry look older.
func Touch(dir string) {
	marker := filepath.Join(dir, usedMarker)
	now := time.Now()
	if fi, err := os.Stat(marker); err == nil {
		if now.Sub(fi.ModTime()) < touchInterval {
			return
		}
		os.Chtimes(marker, now, now)
		return
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return
	}
	if f, err := os.OpenFile(marker, os.O_WRONLY|os.O_CREATE, 0o600); err == nil {
		f.Close()
		os.Chtimes(marker, now, now)
	}
}

// lastUsed is the last use of the entry dir: the time of its marker, else (an entry of
// an older kplan) the modification time of the directory.
func lastUsed(dir string) time.Time {
	if fi, err := os.Stat(filepath.Join(dir, usedMarker)); err == nil {
		return fi.ModTime()
	}
	if fi, err := os.Lstat(dir); err == nil {
		return fi.ModTime()
	}
	return time.Time{}
}

// Entry is a cache entry.
type Entry struct {
	Kind     string
	Dir      string
	LastUsed time.Time
	Size     int64
}

// Limits are the days after which unused entries are removed, 0 to keep them; All
// removes every entry.
type Limits struct {
	ModulesDays, StateDays int
	All                    bool
}

// Off reports whether nothing is to be removed.
func (l Limits) Off() bool { return !l.All && l.ModulesDays == 0 && l.StateDays == 0 }

// LimitsFromEnv returns the limits of ModulesDaysEnv and StateDaysEnv, their defaults if
// unset or empty.
func LimitsFromEnv() (Limits, error) {
	m, err := daysFromEnv(ModulesDaysEnv, DefaultModulesDays)
	if err != nil {
		return Limits{}, err
	}
	s, err := daysFromEnv(StateDaysEnv, DefaultStateDays)
	if err != nil {
		return Limits{}, err
	}
	return Limits{ModulesDays: m, StateDays: s}, nil
}

func daysFromEnv(name string, def int) (int, error) {
	v := strings.TrimSpace(os.Getenv(name))
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("%s=%q: want a number of days, or 0 to keep the entries", name, v)
	}
	return n, nil
}

// CleanResult lists the entries removed (or, dry, to be removed).
type CleanResult struct {
	Root    string
	Removed []Entry
}

// Bytes is the size of the removed entries.
func (r CleanResult) Bytes() int64 {
	var n int64
	for _, e := range r.Removed {
		n += e.Size
	}
	return n
}

// Clean removes the entries of the cache directory unused for longer than the limits,
// and leftovers older than a day; dry only lists them. A package root goes with its
// lock workspace, or alone. Errors do not stop it: they are returned together.
func Clean(limits Limits, dry bool) (CleanResult, error) {
	return clean(cacheRoot(), limits, dry, time.Now())
}

func clean(root string, limits Limits, dry bool, now time.Time) (CleanResult, error) {
	res := CleanResult{Root: root}
	if limits.Off() {
		return res, nil
	}
	expired := func(dir string, days int) bool {
		if limits.All {
			return true
		}
		return days > 0 && now.Sub(lastUsed(dir)) > time.Duration(days)*24*time.Hour
	}
	old := func(dir string) bool {
		fi, err := os.Lstat(dir)
		return err == nil && (limits.All || now.Sub(fi.ModTime()) > leftoverAge)
	}
	var errs []error
	remove := func(kind, dir string, keepIfUsed int) {
		e := Entry{Kind: kind, Dir: dir, LastUsed: lastUsed(dir), Size: dirSize(dir)}
		if !dry {
			if err := removeEntry(root, dir, keepIfUsed, limits.All, now); err != nil {
				if !errors.Is(err, errInUse) {
					errs = append(errs, err)
				}
				return
			}
		}
		res.Removed = append(res.Removed, e)
	}

	top, err := os.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return res, nil
	} else if err != nil {
		return res, err
	}
	for _, d := range top {
		name, dir := d.Name(), filepath.Join(root, d.Name())
		switch {
		case !d.IsDir():
		case strings.HasPrefix(name, ".staging-") || strings.HasPrefix(name, ".trash-"):
			if old(dir) {
				remove(KindLeftover, dir, 0)
			}
		case lockHashName.MatchString(name):
			if expired(dir, limits.ModulesDays) {
				remove(KindModules, dir, limits.ModulesDays)
				continue
			}
			for _, p := range packageRoots(dir) {
				if expired(p, limits.ModulesDays) {
					remove(KindPackage, p, limits.ModulesDays)
				}
			}
			tmps, _ := filepath.Glob(filepath.Join(dir, ".package-*"))
			for _, p := range tmps {
				if old(p) {
					remove(KindLeftover, p, 0)
				}
			}
		case name == "run" || name == "describe":
			states, _ := os.ReadDir(dir)
			for _, s := range states {
				if s.IsDir() && stateHashName.MatchString(s.Name()) && expired(filepath.Join(dir, s.Name()), limits.StateDays) {
					remove(KindState, filepath.Join(dir, s.Name()), limits.StateDays)
				}
			}
		}
	}
	sort.SliceStable(res.Removed, func(i, j int) bool { return res.Removed[i].LastUsed.Before(res.Removed[j].LastUsed) })
	return res, errors.Join(errs...)
}

// packageRoots returns the package roots of the lock workspace ws:
// packages/[<category>/]<name>/<digest>, the directories with a kcl.mod.
func packageRoots(ws string) []string {
	var roots []string
	base := filepath.Join(ws, "packages")
	filepath.WalkDir(base, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() || p == base {
			return nil
		}
		if _, err := os.Stat(filepath.Join(p, "kcl.mod")); err == nil {
			roots = append(roots, p)
			return fs.SkipDir
		}
		if rel, _ := filepath.Rel(base, p); strings.Count(rel, string(filepath.Separator)) >= 2 {
			return fs.SkipDir
		}
		return nil
	})
	return roots
}

var errInUse = errors.New("in use")

// removeEntry removes the entry dir: renamed into the trash of the cache directory first
// (atomic, so that no command finds it half removed), then deleted. A command that
// recorded its use in between (its marker newer than days) gets it back. Symbolic
// links are removed, not followed.
func removeEntry(root, dir string, days int, all bool, now time.Time) error {
	trash, err := os.MkdirTemp(root, ".trash-")
	if err != nil {
		return err
	}
	moved := filepath.Join(trash, "entry")
	if err := os.Rename(dir, moved); err != nil {
		os.Remove(trash)
		return fmt.Errorf("%s: unable to remove: %w", dir, err)
	}
	if !all && days > 0 && now.Sub(lastUsed(moved)) <= time.Duration(days)*24*time.Hour {
		if err := os.Rename(moved, dir); err == nil {
			os.Remove(trash)
			return errInUse
		}
		// created again in the meantime: the moved one is not needed
	}
	if err := os.RemoveAll(trash); err != nil {
		return fmt.Errorf("%s: unable to remove: %w", dir, err)
	}
	return nil
}

// dirSize is the size of the files under dir (hard links counted in each entry).
func dirSize(dir string) int64 {
	var n int64
	filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if fi, err := d.Info(); err == nil {
				n += fi.Size()
			}
		}
		return nil
	})
	return n
}

// AutoClean is the cleanup after a command: at most once a day per cache directory, by
// one command at a time (others skip it), with the limits of the environment. It
// returns what it removed; ran is false if it was not due or another command is
// cleaning.
func AutoClean() (res CleanResult, ran bool, err error) {
	return autoClean(cacheRoot(), time.Now())
}

func autoClean(root string, now time.Time) (CleanResult, bool, error) {
	limits, err := LimitsFromEnv()
	if err != nil {
		return CleanResult{Root: root}, false, err
	}
	if limits.Off() {
		return CleanResult{Root: root}, false, nil
	}
	stamp := filepath.Join(root, cleanupStamp)
	if fi, err := os.Stat(stamp); err == nil && now.Sub(fi.ModTime()) < cleanupInterval {
		return CleanResult{Root: root}, false, nil
	} else if errors.Is(err, fs.ErrNotExist) {
		if _, err := os.Stat(root); err != nil {
			return CleanResult{Root: root}, false, nil // no cache yet
		}
	}
	lockFile := filepath.Join(root, cleanupLock)
	f, err := os.OpenFile(lockFile, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if fi, statErr := os.Stat(lockFile); statErr == nil && now.Sub(fi.ModTime()) > staleLock {
			os.Remove(lockFile) // the next command cleans
		}
		return CleanResult{Root: root}, false, nil
	}
	f.Close()
	defer os.Remove(lockFile)
	res, err := clean(root, limits, false, now)
	if s, serr := os.OpenFile(stamp, os.O_WRONLY|os.O_CREATE, 0o600); serr == nil {
		s.Close()
		os.Chtimes(stamp, now, now)
	}
	return res, true, err
}
