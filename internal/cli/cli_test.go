package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kplan-k8s/cli/internal/constants"
	"github.com/kplan-k8s/cli/internal/kplan"
	"github.com/kplan-k8s/cli/internal/source"
	"github.com/kplan-k8s/cli/internal/versions"
	"github.com/kplan-k8s/cli/internal/workspace"
)

func TestMain(m *testing.M) {
	// Not the developer's checkouts (KPLAN_LOCAL, e.g. set in a shell profile).
	os.Unsetenv(kplan.LocalEnv)
	os.Unsetenv(kplan.LocalPackagesEnv)
	os.Exit(m.Run())
}

// recorder captures what the command line hands to the commands.
type recorder struct {
	resolve  *kplan.ResolveOptions
	resolved []string // the specs of all resolves
	memos    map[*source.Memo]bool
	render   *kplan.RenderOptions
	run      *kplan.RunOptions
	describe *kplan.DescribeOptions
	pkgTest  *kplan.RunOptions
	prepare  *kplan.PrepareOptions
	push     *kplan.PushOptions
	check    *versions.Options
	update   *versions.Options
	limits   *workspace.Limits
	dry      bool
	cleaned  int // automatic cleanups
	cleanErr error
	err      error
}

func (r *recorder) handlers() handlers {
	return handlers{
		resolve: func(_ context.Context, o kplan.ResolveOptions) error {
			r.resolve, r.resolved = &o, append(r.resolved, o.Spec)
			if r.memos == nil {
				r.memos = map[*source.Memo]bool{}
			}
			r.memos[o.Memo] = true
			return r.err
		},
		render:   func(_ context.Context, o kplan.RenderOptions) error { r.render = &o; return r.err },
		run:      func(_ context.Context, o kplan.RunOptions) error { r.run = &o; return r.err },
		describe: func(_ context.Context, o kplan.DescribeOptions) error { r.describe = &o; return r.err },
		pkgTest:  func(_ context.Context, o kplan.RunOptions) error { r.pkgTest = &o; return r.err },
		prepare:  func(_ context.Context, o kplan.PrepareOptions) error { r.prepare = &o; return r.err },
		push:     func(_ context.Context, o kplan.PushOptions) error { r.push = &o; return r.err },
		check:    func(_ context.Context, o versions.Options) error { r.check = &o; return r.err },
		update:   func(_ context.Context, o versions.Options) error { r.update = &o; return r.err },
		clean: func(l workspace.Limits, dry bool) (workspace.CleanResult, error) {
			r.limits, r.dry = &l, dry
			return workspace.CleanResult{Root: "/cache", Removed: []workspace.Entry{
				{Kind: workspace.KindPackage, Dir: "/cache/0123/packages/web/sha256-1", LastUsed: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), Size: 3 << 20},
			}}, r.err
		},
		autoClean: func() (workspace.CleanResult, bool, error) {
			r.cleaned++
			return workspace.CleanResult{}, true, r.cleanErr
		},
	}
}

func execute(r *recorder, args ...string) (code int, stdout, stderr string) {
	var out, errOut bytes.Buffer
	code = run(context.Background(), args, &out, &errOut, "1.2.3-test", r.handlers())
	return code, out.String(), errOut.String()
}

func TestUsageErrors(t *testing.T) {
	for _, args := range [][]string{
		{"bogus"},
		{"--bogus"},
		{"render"},
		{"render", "a"},
		{"resolve", "--lock"},
		{"resolve", "x", "--lock"},
		{"resolve", "x", "--loc", "x"}, // long flags cannot be abbreviated
		{"prepare"},
		{"prepare", "a", "b"},
		// {"render", "top", "apps/web", "--output", "x"},
		// {"render", "top", "apps/web", "-o", "x"}, // --output was removed
	} {
		var r recorder
		code, stdout, stderr := execute(&r, args...)
		if code != 1 || stdout != "" || !strings.HasPrefix(stderr, "Error: ") {
			t.Errorf("%v: exit %d, stdout %q, stderr %q; want 1, empty, an error", args, code, stdout, stderr)
		}
		if r.resolve != nil || r.render != nil || r.prepare != nil {
			t.Errorf("%v: a command ran despite the usage error", args)
		}
	}
}

func TestHelpAndVersion(t *testing.T) {
	tests := []struct {
		args []string
		want []string
	}{
		{nil, []string{"kplan", "resolve", "render", "prepare"}},
		{[]string{"prepare", "--help"}, []string{"prepare SPEC", "--crs", "--platform", "--lock"}},
		{[]string{"--help"}, []string{"kplan", "resolve", "render"}},
		{[]string{"render", "--help"}, []string{"render TOPDIR APP", "--spec", "--lock", "--verbose", "--debug"}},
		{[]string{"--version"}, []string{"kplan version 1.2.3-test"}},
	}
	for _, tt := range tests {
		var r recorder
		code, stdout, _ := execute(&r, tt.args...)
		if code != 0 {
			t.Errorf("%v: exit %d", tt.args, code)
		}
		for _, w := range tt.want {
			if !strings.Contains(stdout, w) {
				t.Errorf("%v: stdout lacks %q:\n%s", tt.args, w, stdout)
			}
		}
	}
}

func TestOptions(t *testing.T) {
	tests := []struct {
		args                 []string
		spec, lock, app, top string
		verbose, debugLog    bool
	}{
		{args: []string{"resolve", "kplan.yaml"}, spec: "kplan.yaml", lock: "kplan.lock.yaml"},
		{args: []string{"resolve", "conf/app.yaml"}, spec: "conf/app.yaml", lock: filepath.Join("conf", "app.lock.yaml")},
		{args: []string{"resolve", "a.yaml", "--lock", "out/x.yaml", "-vd"}, spec: "a.yaml", lock: "out/x.yaml", verbose: true, debugLog: true},
		// Flags may follow the positional argument.
		{args: []string{"render", "/tmp", "apps/web", "--spec", "s.yaml", "-v"}, top: "/tmp", app: "apps/web", spec: "s.yaml", lock: "s.lock.yaml", verbose: true},
		{args: []string{"render", "/tmp", "--", "-weird"}, top: "/tmp", app: "-weird", spec: "kplan.yaml", lock: "kplan.lock.yaml"},
	}
	for _, tt := range tests {
		var r recorder
		if code, _, stderr := execute(&r, tt.args...); code != 0 {
			t.Fatalf("%v: exit %d, stderr %q", tt.args, code, stderr)
		}
		if r.render == nil {
			o := r.resolve
			if o.Spec != tt.spec || o.Lock != tt.lock || o.Log.IsVerbose() != tt.verbose || o.Log.IsDebug() != tt.debugLog {
				t.Errorf("%v: got spec %q lock %q verbose %v debug %v", tt.args, o.Spec, o.Lock, o.Log.IsVerbose(), o.Log.IsDebug())
			}
		} else {
			o := r.render
			if r.render.App != tt.app {
				t.Errorf("%v: app = %q, want %q", tt.args, r.render.App, tt.app)
			}
			if o.Spec != tt.spec || o.Lock != tt.lock || o.Log.IsVerbose() != tt.verbose || o.Log.IsDebug() != tt.debugLog {
				t.Errorf("%v: got spec %q lock %q verbose %v debug %v", tt.args, o.Spec, o.Lock, o.Log.IsVerbose(), o.Log.IsDebug())
			}
		}
	}
}

func TestPrepareOptions(t *testing.T) {
	var r recorder
	if code, _, stderr := execute(&r, "prepare", "conf/kplan.yaml", "-v"); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	o := r.prepare
	if o.Spec != "conf/kplan.yaml" || o.Lock != filepath.Join("conf", "kplan.lock.yaml") || o.CRS != "" || o.Platform != "" || !o.Log.IsVerbose() || o.Version != "1.2.3-test" {
		t.Errorf("options = %+v", *o)
	}
	r = recorder{}
	execute(&r, "prepare", "kplan.yaml", "--crs", "x/crs", "--platform", "platform", "--lock", "l.yaml", "--check")
	if o := r.prepare; o.CRS != "x/crs" || o.Platform != "platform" || o.Lock != "l.yaml" || !o.Check {
		t.Errorf("options = %+v", *o)
	}
}

// resolve prepares the checkout after writing the lock file, with prepare's flags.
func TestResolvePrepares(t *testing.T) {
	var r recorder
	if code, _, stderr := execute(&r, "resolve", "conf/kplan.yaml", "-v"); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	o := r.resolve.Prepare
	if o == nil {
		t.Fatal("resolve does not prepare")
	}
	if o.Spec != "conf/kplan.yaml" || o.Lock != filepath.Join("conf", "kplan.lock.yaml") || o.CRS != "" || o.Platform != "" || o.Check || !o.Log.IsVerbose() || o.Version != "1.2.3-test" {
		t.Errorf("options = %+v", *o)
	}

	r = recorder{}
	execute(&r, "resolve", "kplan.yaml", "--crs", "x/crs", "--platform", "platform", "--lock", "l.yaml")
	if o := r.resolve.Prepare; o == nil || o.CRS != "x/crs" || o.Platform != "platform" || o.Lock != "l.yaml" {
		t.Errorf("options = %+v", o)
	}

	r = recorder{}
	if code, _, stderr := execute(&r, "resolve", "kplan.yaml", "--no-prepare"); code != 0 || r.resolve == nil || r.resolve.Prepare != nil {
		t.Errorf("--no-prepare: exit %d, stderr %q, options %+v", code, stderr, r.resolve)
	}
	for _, flag := range []string{"--crs", "--platform"} {
		r = recorder{}
		if code, _, stderr := execute(&r, "resolve", "kplan.yaml", "--no-prepare", flag, "x"); code != 1 || !strings.Contains(stderr, "no-prepare") || r.resolve != nil {
			t.Errorf("--no-prepare %s: exit %d, stderr %q", flag, code, stderr)
		}
	}
}

func TestVersionsOptions(t *testing.T) {
	t.Setenv("CUSTOM_OCI", "")
	var r recorder
	if code, _, stderr := execute(&r, "versions", "check"); code != 0 || r.check == nil {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	if o := r.check; strings.Join(o.Dirs, ",") != "." || len(o.Components) != 0 || o.Offline || o.Reverse || o.CustomOCI != "" || o.Log.IsVerbose() {
		t.Errorf("check options = %+v", *o)
	}
	r = recorder{}
	execute(&r, "versions", "check", "platform", "apps", "-C", "schema", "--dir", "engine", "--offline", "--rev", "--oci", "oci.example.com/kplan", "-v")
	if o := r.check; strings.Join(o.Components, ",") != "platform,apps" || strings.Join(o.Dirs, ",") != "schema,engine" || !o.Offline || !o.Reverse || o.CustomOCI != "oci.example.com/kplan" || !o.Log.IsVerbose() {
		t.Errorf("check options = %+v", *o)
	}
	r = recorder{}
	execute(&r, "versions", "update", "platform", "-n")
	if o := r.update; o == nil || strings.Join(o.Components, ",") != "platform" || strings.Join(o.Dirs, ",") != "." || !o.DryRun {
		t.Errorf("update options = %+v", o)
	}
	r = recorder{}
	if code, _, stderr := execute(&r, "versions", "update"); code != 0 || r.update == nil || len(r.update.Components) != 0 {
		t.Errorf("update without COMPONENT: exit %d, stderr %q", code, stderr)
	}
	r = recorder{}
	if code, _, stderr := execute(&r, "versions", "update", "--to", "1.0"); code != 1 || !strings.Contains(stderr, "unknown flag: --to") {
		t.Errorf("--to: exit %d, stderr %q", code, stderr)
	}
}

func TestVersionsCustomOCIFromEnvironment(t *testing.T) {
	t.Setenv("CUSTOM_OCI", "oci.example.com/test")
	var r recorder
	execute(&r, "versions", "check")
	if r.check == nil || r.check.CustomOCI != "oci.example.com/test" {
		t.Errorf("check options = %+v", r.check)
	}
}

func TestResolveCustomOCI(t *testing.T) {
	t.Setenv("CUSTOM_OCI", "oci.example.com/test")
	var r recorder
	execute(&r, "resolve", "kplan.yaml")
	if r.resolve == nil || r.resolve.CustomOCI != "oci.example.com/test" {
		t.Errorf("resolve options = %+v", r.resolve)
	}
	r = recorder{}
	execute(&r, "resolve", "kplan.yaml", "--oci", "oci.example.com/other")
	if r.resolve == nil || r.resolve.CustomOCI != "oci.example.com/other" || r.resolve.Quiet {
		t.Errorf("resolve options = %+v", r.resolve)
	}
	r = recorder{}
	execute(&r, "resolve", "kplan.yaml", "-q")
	if r.resolve == nil || !r.resolve.Quiet {
		t.Errorf("resolve -q options = %+v", r.resolve)
	}
}

func TestRuntimeError(t *testing.T) {
	r := recorder{err: errors.New("digest mismatch for 'engine'")}
	code, stdout, stderr := execute(&r, "render", "/tmp", "apps/web")
	if code != 1 || stdout != "" || stderr != "Error: digest mismatch for 'engine'\n" {
		t.Errorf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
}

// Errors are printed with credentials in URLs hidden.
func TestErrorsAreRedacted(t *testing.T) {
	r := recorder{err: errors.New("command failed: git clone -- https://user:ghp_secret@github.com/o/r")}
	_, _, stderr := execute(&r, "resolve", "kplan.yaml")
	if strings.Contains(stderr, "ghp_secret") || !strings.Contains(stderr, "https://xxxxx@github.com/o/r") {
		t.Errorf("stderr = %q", stderr)
	}
}

func TestTimeout(t *testing.T) {
	slow := handlers{resolve: func(ctx context.Context, _ kplan.ResolveOptions) error {
		<-ctx.Done()
		return fmt.Errorf("command interrupted: git: %w", ctx.Err())
	}}
	t.Setenv(TimeoutEnv, "50ms")
	var out, errOut bytes.Buffer
	start := time.Now()
	code := run(context.Background(), []string{"resolve", "chk.yaml"}, &out, &errOut, "v", slow)
	if code != 1 || !strings.Contains(errOut.String(), "time limit 50ms; set KPLAN_TIMEOUT") || time.Since(start) > 5*time.Second {
		t.Errorf("exit %d after %v, stderr %q", code, time.Since(start), errOut.String())
	}
	for value, want := range map[string]time.Duration{"": constants.DefaultTimeout, "0": 0, "90s": 90 * time.Second} {
		t.Setenv(TimeoutEnv, value)
		if got, err := timeoutFromEnv(); err != nil || got != want {
			t.Errorf("%s=%q: %v, %v; want %v", TimeoutEnv, value, got, err, want)
		}
	}
	for _, bad := range []string{"10", "soon", "-1s"} {
		t.Setenv(TimeoutEnv, bad)
		var r recorder
		if code, _, stderr := execute(&r, "resolve"); code != 1 || !strings.Contains(stderr, TimeoutEnv) || r.resolve != nil {
			t.Errorf("%s=%q: exit %d, stderr %q", TimeoutEnv, bad, code, stderr)
		}
	}
}

func TestDefaultLockPath(t *testing.T) {
	tests := []struct{ spec, want string }{
		{"kplan.yaml", "kplan.lock.yaml"},
		{"./kplan.yaml", "kplan.lock.yaml"},
		{"conf/app.yaml", "conf/app.lock.yaml"},
		{"a.b.yaml", "a.b.lock.yaml"},
		{"noext", "noext.lock"},
		{".hidden", ".hidden.lock"},
		{"dir/", "dir/kplan.lock.yaml"},
	}
	for _, tt := range tests {
		if got := defaultLockPath("", filepath.FromSlash(tt.spec)); got != filepath.FromSlash(tt.want) {
			t.Errorf("defaultLockPath(%q) = %q, want %q", tt.spec, got, tt.want)
		}
	}
}

func TestResolveDirectory(t *testing.T) {
	root := t.TempDir()
	app := "apiVersion: kplan.io/v1alpha1\nkind: KPlan\nspec:\n  package: { type: oci, url: r.example.com/packages/app, version: 1.0.0 }\n"
	base := "apiVersion: kplan.io/v1alpha1\nkind: KPlan\nspec:\n  platform: { type: oci, url: r.example.com/platform, version: 1.0.0 }\n"
	for name, content := range map[string]string{
		"kplan.yaml":              base, // a base: not resolved on its own
		"base/kplan.yaml":         base,
		"apps/kplan.yaml":         app,
		"apps/team/kplan.yaml":    app,
		"apps/build/kplan.yaml":   app,
		"apps/.hidden/kplan.yaml": app,
		"lib/kplan.yaml":          "apiVersion: kplan.io/v1alpha1\nkind: KPlanPackage\nversion: 0.1.0\n",
		"lib/apps/kplan.yaml":     app,
	} {
		p := filepath.Join(root, name)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(content), 0o644)
	}
	var r recorder
	code, _, stderr := execute(&r, "resolve", root)
	want := []string{filepath.Join(root, "apps/kplan.yaml"), filepath.Join(root, "apps/team/kplan.yaml"), filepath.Join(root, "lib/apps/kplan.yaml")}
	if code != 0 || strings.Join(r.resolved, ",") != strings.Join(want, ",") {
		t.Fatalf("exit %d, resolved %v, stderr %q", code, r.resolved, stderr)
	}
	// sharing their downloads
	if len(r.memos) != 1 || r.memos[nil] {
		t.Errorf("memos = %v, want one for all specs", r.memos)
	}
	// each with its own lock (and crs, decided per spec)
	if o := r.resolve; o.Lock != filepath.Join(root, "lib/apps/kplan.lock.yaml") || o.Prepare == nil || o.Prepare.CRS != "" {
		t.Errorf("options = %+v", *o)
	}
	// failures are reported per spec, the others resolved
	r = recorder{err: errors.New("schema version mismatch")}
	code, _, stderr = execute(&r, "resolve", root)
	if code != 1 || len(r.resolved) != 3 || strings.Count(stderr, "schema version mismatch") != 3 || !strings.Contains(stderr, "resolve failed for ") {
		t.Errorf("failures: exit %d, resolved %v, stderr %q", code, r.resolved, stderr)
	}
	r = recorder{}
	if code, _, stderr := execute(&r, "resolve", root, "--lock", "x.lock.yaml"); code != 1 || !strings.Contains(stderr, "not with a directory") {
		t.Errorf("--lock: exit %d, stderr %q", code, stderr)
	}
	os.MkdirAll(filepath.Join(root, "empty"), 0o755)
	if code, _, stderr := execute(&r, "resolve", filepath.Join(root, "empty")); code != 1 || !strings.Contains(stderr, "no application spec") {
		t.Errorf("empty: exit %d, stderr %q", code, stderr)
	}
	if code, _, stderr := execute(&r, "resolve", filepath.Join(root, "base")); code != 1 || !strings.Contains(stderr, "no application spec with a package") {
		t.Errorf("only a base: exit %d, stderr %q", code, stderr)
	}
}

// run renders PATH (a directory or its main.k) with the top of its git repository as TOP.
func TestRunCommand(t *testing.T) {
	t.Setenv(kplan.LocalPackagesEnv, "/src/packages")
	t.Setenv("CUSTOM_OCI", "r.example.com/test")
	var r recorder
	if code, _, stderr := execute(&r, "run", "apps/web", "--lock", "x.lock.yaml", "--platform", "../platform", "--refresh"); code != 0 {
		t.Fatalf("exit %d, %s", code, stderr)
	}
	o := r.run
	if o.Path != "apps/web" || o.Spec != "kplan.yaml" || o.Lock != "x.lock.yaml" || o.Packages != "/src/packages" || o.Package != "" ||
		o.Platform != "../platform" || o.CustomOCI != "r.example.com/test" || !o.Refresh || o.Version != "1.2.3-test" {
		t.Errorf("run = %+v", *o)
	}
	if code, _, stderr := execute(&r, "run", "apps/web/main.k", "--packages", "", "--package", "lib/mosquitto", "--oci", ""); code != 0 {
		t.Fatalf("exit %d, %s", code, stderr)
	}
	if o := r.run; o.Path != "apps/web/main.k" || o.Lock != "kplan.lock.yaml" || o.Packages != "" || o.Package != "lib/mosquitto" || o.CustomOCI != "" || o.Refresh {
		t.Errorf("run = %+v", *o)
	}
}

func TestPushCommand(t *testing.T) {
	var r recorder
	if code, _, stderr := execute(&r, "push", "build/kubectl", "r.example.com/kplan/kubectl", "-v"); code != 0 {
		t.Fatalf("exit %d, %s", code, stderr)
	}
	if r.push.Dir != "build/kubectl" || r.push.Repository != "r.example.com/kplan/kubectl" || !r.push.Log.IsVerbose() {
		t.Errorf("push = %+v", *r.push)
	}
	if code, _, _ := execute(&r, "push", "build/kubectl"); code != 1 {
		t.Errorf("one argument: exit %d", code)
	}
}

func TestDescribeCommand(t *testing.T) {
	var r recorder
	if code, _, stderr := execute(&r, "describe", "r.example.com/packages/messaging/mosquitto:2.0.22", "-o", "yaml", "--platform", "../platform"); code != 0 {
		t.Fatalf("exit %d, %s", code, stderr)
	}
	if o := r.describe; o.Target != "r.example.com/packages/messaging/mosquitto:2.0.22" || !o.YAML || o.Platform != "../platform" || o.Spec != "kplan.yaml" || o.Lock != "kplan.lock.yaml" {
		t.Errorf("describe = %+v", *o)
	}
	r = recorder{}
	if code, _, stderr := execute(&r, "describe", "apps/web", "-o", "json"); code != 1 || !strings.Contains(stderr, "want text or yaml") || r.describe != nil {
		t.Errorf("-o json: exit %d, %s", code, stderr)
	}
}

func TestPackageTestCommand(t *testing.T) {
	var r recorder
	if code, _, stderr := execute(&r, "package-test", "apps/hello", "--platform", "../platform", "--refresh"); code != 0 {
		t.Fatalf("exit %d, %s", code, stderr)
	}
	if o := r.pkgTest; o.Path != "apps/hello" || o.Platform != "../platform" || !o.Refresh || o.Spec != "kplan.yaml" || o.Lock != "kplan.lock.yaml" || o.Version != "1.2.3-test" {
		t.Errorf("package-test = %+v", *o)
	}
}

// KPLAN_LOCAL reaches run, describe and package-test; the commands that take published
// modules only warn about it.
func TestLocalEnvironment(t *testing.T) {
	t.Setenv(kplan.LocalEnv, "auto:"+t.TempDir())
	var r recorder
	for _, args := range [][]string{{"run", "apps/web"}, {"describe", "apps/web"}, {"package-test", "apps/web"}} {
		if code, _, stderr := execute(&r, args...); code != 0 {
			t.Fatalf("%v: exit %d, %s", args, code, stderr)
		}
	}
	if r.run.Local == nil || r.describe.Local == nil || r.pkgTest.Local == nil {
		t.Errorf("checkouts not handed over: %v %v %v", r.run.Local, r.describe.Local, r.pkgTest.Local)
	}
	for _, args := range [][]string{{"resolve", "kplan.yaml"}, {"render", ".", "apps/web"}, {"versions", "check"}, {"versions", "update"}} {
		code, _, stderr := execute(&r, args...)
		if want := "warning: KPLAN_LOCAL is ignored by " + args[0]; code != 0 || !strings.Contains(stderr, want) {
			t.Errorf("%v: exit %d, stderr %q, want %q", args, code, stderr, want)
		}
	}

	t.Setenv(kplan.LocalEnv, "engin:/x")
	if code, _, stderr := execute(&r, "run", "apps/web"); code == 0 || !strings.Contains(stderr, `KPLAN_LOCAL: "engin:/x": unknown tag "engin"`) {
		t.Errorf("exit %d, stderr %q", code, stderr)
	}
	t.Setenv(kplan.LocalEnv, "")
	if code, _, stderr := execute(&r, "resolve", "kplan.yaml"); code != 0 || strings.Contains(stderr, "warning") {
		t.Errorf("exit %d, stderr %q", code, stderr)
	}
}

func TestResolveShow(t *testing.T) {
	var r recorder
	for _, show := range []bool{false, true} {
		args := []string{"resolve", "kplan.yaml"}
		if show {
			args = append(args, "--show")
		}
		if code, _, stderr := execute(&r, args...); code != 0 || r.resolve.Show != show {
			t.Errorf("%v: exit %d, Show %v, stderr %s", args, code, r.resolve.Show, stderr)
		}
	}
}

func TestCacheClean(t *testing.T) {
	t.Setenv(workspace.ModulesDaysEnv, "2")
	t.Setenv(workspace.StateDaysEnv, "")
	tests := []struct {
		args []string
		want workspace.Limits
		dry  bool
	}{
		{[]string{"cache", "clean"}, workspace.Limits{ModulesDays: 2, StateDays: workspace.DefaultStateDays}, false},
		{[]string{"cache", "clean", "--days", "3", "-n"}, workspace.Limits{ModulesDays: 3, StateDays: 3}, true},
		{[]string{"cache", "clean", "--all"}, workspace.Limits{All: true}, false},
	}
	for _, tt := range tests {
		var r recorder
		code, stdout, stderr := execute(&r, tt.args...)
		if code != 0 || r.limits == nil || *r.limits != tt.want || r.dry != tt.dry {
			t.Errorf("%v: exit %d (%s), limits %+v, dry %v", tt.args, code, stderr, r.limits, r.dry)
			continue
		}
		verb := "removed"
		if tt.dry {
			verb = "would remove"
		}
		want := verb + " package 0123/packages/web/sha256-1 (last used 2026-10-01, 3.0 MiB)\n/cache: " + verb + " 1 entries, 3.0 MiB\n"
		if stdout != want {
			t.Errorf("%v: stdout %q, want %q", tt.args, stdout, want)
		}
		if r.cleaned != 0 {
			t.Errorf("%v: automatic cleanup after cache clean", tt.args)
		}
	}
	for _, args := range [][]string{{"cache", "clean", "--days", "0"}, {"cache", "clean", "--days", "1", "--all"}, {"cache", "clean", "x"}} {
		var r recorder
		if code, _, _ := execute(&r, args...); code != 1 || r.limits != nil {
			t.Errorf("%v: exit %d, cleaned %v", args, code, r.limits)
		}
	}
	t.Setenv(workspace.StateDaysEnv, "x")
	var r recorder
	if code, _, stderr := execute(&r, "cache", "clean"); code != 1 || !strings.Contains(stderr, workspace.StateDaysEnv) {
		t.Errorf("invalid setting: exit %d, stderr %q", code, stderr)
	}
}

func TestAutoCleanAfterCacheCommands(t *testing.T) {
	for _, tt := range []struct {
		args []string
		want int
	}{
		{[]string{"render", "top", "apps/web"}, 1},
		{[]string{"resolve", "kplan.yaml"}, 1},
		{[]string{"push", "dir", "repo"}, 0},
		{[]string{"versions", "check"}, 0},
		{[]string{"--version"}, 0},
	} {
		var r recorder
		execute(&r, tt.args...)
		if r.cleaned != tt.want {
			t.Errorf("%v: %d cleanups, want %d", tt.args, r.cleaned, tt.want)
		}
	}
	// a failing cleanup is a warning; the command's result stays
	r := recorder{cleanErr: errors.New("boom")}
	code, _, stderr := execute(&r, "render", "top", "apps/web")
	if code != 0 || !strings.Contains(stderr, "warning: cache cleanup: boom") {
		t.Errorf("exit %d, stderr %q", code, stderr)
	}
}
