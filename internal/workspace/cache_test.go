package workspace

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kplan-k8s/cli/internal/diag"
)

const (
	wsHash   = "0123456789abcdef0123456789abcdef"
	wsHash2  = "fedcba9876543210fedcba9876543210"
	runHash  = "0123456789abcdef"
	descHash = "fedcba9876543210"
)

// mkEntry creates the directory p with a file and, unless used is zero, its marker
// with the time used.
func mkEntry(t *testing.T, p string, used time.Time) string {
	t.Helper()
	if err := os.MkdirAll(p, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p, "file"), []byte("12345"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !used.IsZero() {
		m := filepath.Join(p, usedMarker)
		os.WriteFile(m, nil, 0o600)
		if err := os.Chtimes(m, used, used); err != nil {
			t.Fatal(err)
		}
	}
	return p
}

func age(t *testing.T, p string, at time.Time) {
	t.Helper()
	if err := os.Chtimes(p, at, at); err != nil {
		t.Fatal(err)
	}
}

func gone(p string) bool { _, err := os.Lstat(p); return os.IsNotExist(err) }

func TestCleanRemovesUnusedEntries(t *testing.T) {
	root := t.TempDir()
	now := time.Now()
	days := func(n int) time.Time { return now.Add(-time.Duration(n) * 24 * time.Hour) }

	// a used workspace with an old and a recent package (with and without category)
	ws := mkEntry(t, filepath.Join(root, wsHash), days(1))
	oldPkg := mkEntry(t, filepath.Join(ws, "packages", "messaging", "mosquitto", "sha256-old"), days(10))
	os.WriteFile(filepath.Join(oldPkg, "kcl.mod"), nil, 0o600)
	newPkg := mkEntry(t, filepath.Join(ws, "packages", "web", "sha256-new"), days(2))
	os.WriteFile(filepath.Join(newPkg, "kcl.mod"), nil, 0o600)
	pkgTmp := mkEntry(t, filepath.Join(ws, ".package-123"), time.Time{})
	age(t, pkgTmp, days(2))
	// an unused workspace, with its packages
	ws2 := mkEntry(t, filepath.Join(root, wsHash2), days(8))
	ws2Pkg := mkEntry(t, filepath.Join(ws2, "packages", "web", "sha256-x"), days(1))
	os.WriteFile(filepath.Join(ws2Pkg, "kcl.mod"), nil, 0o600)
	// states: an old run state linking to a checkout, a recent describe state
	checkout := mkEntry(t, filepath.Join(t.TempDir(), "checkout"), time.Time{})
	runState := mkEntry(t, filepath.Join(root, "run", runHash), days(31))
	os.MkdirAll(filepath.Join(runState, "live", "packages"), 0o700)
	if err := os.Symlink(checkout, filepath.Join(runState, "live", "packages", "web")); err != nil {
		t.Fatal(err)
	}
	descState := mkEntry(t, filepath.Join(root, "describe", descHash), days(29))
	// leftovers: an old and a new staging directory
	oldStaging := mkEntry(t, filepath.Join(root, ".staging-1"), time.Time{})
	age(t, oldStaging, days(2))
	newStaging := mkEntry(t, filepath.Join(root, ".staging-2"), time.Time{})
	// not kplan's: other directories in the cache directory stay
	foreign := mkEntry(t, filepath.Join(root, "other"), days(100))
	age(t, foreign, days(100))
	foreignRun := mkEntry(t, filepath.Join(root, "run", "not-a-hash"), days(100))

	limits := Limits{ModulesDays: 7, StateDays: 30}
	dry, err := clean(root, limits, true, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(dry.Removed) != 5 || gone(oldPkg) || gone(ws2) {
		t.Fatalf("dry run: %d entries, or removed something", len(dry.Removed))
	}

	res, err := clean(root, limits, false, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{oldPkg, ws2, runState, oldStaging, pkgTmp} {
		if !gone(p) {
			t.Errorf("%s: not removed", p)
		}
	}
	for _, p := range []string{ws, newPkg, descState, newStaging, foreign, foreignRun, checkout, filepath.Join(checkout, "file")} {
		if gone(p) {
			t.Errorf("%s: removed", p)
		}
	}
	kinds := map[string]int{}
	for _, e := range res.Removed {
		kinds[e.Kind]++
	}
	if kinds[KindPackage] != 1 || kinds[KindModules] != 1 || kinds[KindState] != 1 || kinds[KindLeftover] != 2 {
		t.Errorf("removed: %v", kinds)
	}
	if res.Bytes() == 0 {
		t.Error("no size")
	}
	if trash, _ := filepath.Glob(filepath.Join(root, ".trash-*")); len(trash) != 0 {
		t.Errorf("trash left: %v", trash)
	}
}

func TestCleanLimitsZeroKeepsAndAllRemoves(t *testing.T) {
	root := t.TempDir()
	old := time.Now().Add(-1000 * 24 * time.Hour)
	ws := mkEntry(t, filepath.Join(root, wsHash), old)
	state := mkEntry(t, filepath.Join(root, "run", runHash), old)

	if res, err := clean(root, Limits{ModulesDays: 0, StateDays: 1}, false, time.Now()); err != nil || len(res.Removed) != 1 || gone(ws) || !gone(state) {
		t.Fatalf("modules 0: %v %v", res.Removed, err)
	}
	fresh := mkEntry(t, filepath.Join(root, wsHash2), time.Now())
	if _, err := clean(root, Limits{All: true}, false, time.Now()); err != nil || !gone(ws) || !gone(fresh) {
		t.Fatalf("all: %v", err)
	}
}

func TestRemoveEntryKeepsAnEntryUsedMeanwhile(t *testing.T) {
	root := t.TempDir()
	now := time.Now()
	// the marker is recent: a command used it after the cleanup found it unused
	ws := mkEntry(t, filepath.Join(root, wsHash), now)
	if err := removeEntry(root, ws, 7, false, now); err != errInUse {
		t.Fatalf("err = %v, want errInUse", err)
	}
	if gone(filepath.Join(ws, "file")) {
		t.Error("entry used meanwhile was removed")
	}
	if trash, _ := filepath.Glob(filepath.Join(root, ".trash-*")); len(trash) != 0 {
		t.Errorf("trash left: %v", trash)
	}
}

func TestTouchIsThrottled(t *testing.T) {
	dir := t.TempDir()
	Touch(filepath.Join(dir, "missing")) // no error, nothing created
	if !gone(filepath.Join(dir, "missing")) {
		t.Fatal("Touch created the entry")
	}
	Touch(dir)
	m := filepath.Join(dir, usedMarker)
	recent := time.Now().Add(-30 * time.Minute)
	os.Chtimes(m, recent, recent)
	Touch(dir)
	if fi, _ := os.Stat(m); !fi.ModTime().Equal(recent) {
		t.Error("marker written within the hour")
	}
	old := time.Now().Add(-2 * time.Hour)
	os.Chtimes(m, old, old)
	Touch(dir)
	if fi, _ := os.Stat(m); time.Since(fi.ModTime()) > time.Minute {
		t.Error("marker not updated after an hour")
	}
}

func TestNewAndLookupRecordUse(t *testing.T) {
	root := t.TempDir()
	t.Setenv(CacheDirEnv, root)
	old := time.Now().Add(-10 * 24 * time.Hour)
	mkEntry(t, filepath.Join(root, wsHash), old)
	if Lookup(wsHash, diag.New(io.Discard, false, false)) == nil {
		t.Fatal("not found")
	}
	if time.Since(lastUsed(filepath.Join(root, wsHash))) > time.Minute {
		t.Error("Lookup did not record the use")
	}
}

func TestLimitsFromEnv(t *testing.T) {
	t.Setenv(ModulesDaysEnv, "")
	t.Setenv(StateDaysEnv, "")
	if l, err := LimitsFromEnv(); err != nil || l.ModulesDays != DefaultModulesDays || l.StateDays != DefaultStateDays {
		t.Errorf("defaults: %+v %v", l, err)
	}
	t.Setenv(ModulesDaysEnv, "2")
	t.Setenv(StateDaysEnv, "0")
	if l, err := LimitsFromEnv(); err != nil || l.ModulesDays != 2 || l.StateDays != 0 {
		t.Errorf("2/0: %+v %v", l, err)
	}
	for _, bad := range []string{"-1", "x", "1.5"} {
		t.Setenv(StateDaysEnv, bad)
		if _, err := LimitsFromEnv(); err == nil || !strings.Contains(err.Error(), StateDaysEnv) {
			t.Errorf("%q: err = %v", bad, err)
		}
	}
}

func TestAutoCleanOnceADay(t *testing.T) {
	root := t.TempDir()
	t.Setenv(ModulesDaysEnv, "")
	t.Setenv(StateDaysEnv, "")
	now := time.Now()
	old := now.Add(-100 * 24 * time.Hour)
	ws := mkEntry(t, filepath.Join(root, wsHash), old)
	if _, ran, err := autoClean(root, now); err != nil || !ran || !gone(ws) {
		t.Fatalf("first: ran %v, err %v, removed %v", ran, err, gone(ws))
	}
	ws = mkEntry(t, filepath.Join(root, wsHash), old)
	if _, ran, _ := autoClean(root, now.Add(time.Hour)); ran || gone(ws) {
		t.Fatal("cleaned twice within a day")
	}
	if _, ran, _ := autoClean(root, now.Add(25*time.Hour)); !ran || !gone(ws) {
		t.Fatal("not cleaned after a day")
	}
	// another command is cleaning
	os.WriteFile(filepath.Join(root, cleanupLock), nil, 0o600)
	age(t, filepath.Join(root, cleanupLock), now.Add(50*time.Hour))
	if _, ran, _ := autoClean(root, now.Add(50*time.Hour)); ran {
		t.Fatal("cleaned while locked")
	}
	if gone(filepath.Join(root, cleanupLock)) {
		t.Fatal("recent lock removed")
	}
	// both limits 0: off
	t.Setenv(ModulesDaysEnv, "0")
	t.Setenv(StateDaysEnv, "0")
	os.Remove(filepath.Join(root, cleanupLock))
	if _, ran, _ := autoClean(root, now.Add(100*time.Hour)); ran {
		t.Fatal("cleaned with both limits 0")
	}
	// an invalid setting is an error, nothing is removed
	t.Setenv(StateDaysEnv, "x")
	if _, ran, err := autoClean(root, now.Add(100*time.Hour)); ran || err == nil {
		t.Fatal("invalid setting accepted")
	}
}
