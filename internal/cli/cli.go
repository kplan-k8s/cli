// Package cli defines the kplan command line: commands, flags and help.
package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/kplan-k8s/cli/internal/constants"
	"github.com/kplan-k8s/cli/internal/diag"
	"github.com/kplan-k8s/cli/internal/kplan"
	"github.com/kplan-k8s/cli/internal/source"
	"github.com/kplan-k8s/cli/internal/spec"
	"github.com/kplan-k8s/cli/internal/versions"
	"github.com/kplan-k8s/cli/internal/workspace"
)

// handlers run the commands once the command line has been parsed; tests replace them.
type handlers struct {
	resolve  func(context.Context, kplan.ResolveOptions) error
	render   func(context.Context, kplan.RenderOptions) error
	run      func(context.Context, kplan.RunOptions) error
	describe func(context.Context, kplan.DescribeOptions) error
	pkgTest  func(context.Context, kplan.RunOptions) error
	prepare  func(context.Context, kplan.PrepareOptions) error
	push     func(context.Context, kplan.PushOptions) error
	// platformBuild and platformList are kplan platform build and list
	platformBuild func(kplan.PlatformBuildOptions) error
	platformList  func(kplan.PlatformListOptions) error
	platformAff   func(kplan.PlatformAffectedOptions) error
	check         func(context.Context, versions.Options) error
	update        func(context.Context, versions.Options) error
	list          func(context.Context, versions.ListOptions) error
	clean         func(limits workspace.Limits, dry bool) (workspace.CleanResult, error)
	// autoClean runs after the commands that use the cache; nil: none
	autoClean func() (workspace.CleanResult, bool, error)
}

// cacheCommands are the commands after which the cache is cleaned (at most once a day).
var cacheCommands = map[string]bool{"resolve": true, "render": true, "run": true, "describe": true, "package-test": true, "prepare": true}

// TimeoutEnv names the environment variable with the time limit for a whole run,
// as a Go duration such as "90s" or "15m"; "0" means no limit.
const TimeoutEnv = "KPLAN_TIMEOUT"

// Run executes the command line args (without the program name). It returns 0 on
// success and 1 on any error, which it prints to stderr.
func Run(ctx context.Context, args []string, stdout, stderr io.Writer, version string) int {
	if diag.Colors(stderr) {
		// Error:, warning: and note: stand out on a terminal
		stderr = diag.ColorMessages(stderr)
	}
	return run(ctx, args, stdout, stderr, version, handlers{resolve: kplan.Resolve, render: kplan.Render, run: kplan.Run, describe: kplan.Describe, pkgTest: kplan.PackageTest, prepare: kplan.Prepare, push: kplan.Push, platformBuild: kplan.PlatformBuild, platformList: kplan.PlatformList, platformAff: kplan.PlatformAffected, check: versions.Check, update: versions.Update, list: versions.List, clean: workspace.Clean, autoClean: workspace.AutoClean})
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer, version string, h handlers) int {
	root := &cobra.Command{
		Use:     "kplan",
		Short:   "Resolve and render KCL applications for Kubernetes",
		Version: version,
		// Errors are printed below (redacted), without the usage text.
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.AddCommand(resolveCommand(stderr, version, h), renderCommand(stdout, stderr, version, h), runCommand(stdout, stderr, version, h), describeCommand(stdout, stderr, version, h), packageTestCommand(stdout, stderr, version, h), prepareCommand(stderr, version, h), pushCommand(stdout, stderr, h), platformCommand(os.Stdin, stdout, h), versionsCommand(stdout, stderr, h), cacheCommand(stdout, h))
	root.SetArgs(args)
	root.SetOut(stdout)
	root.SetErr(stderr)

	err := func() error {
		timeout, err := timeoutFromEnv()
		if err != nil {
			return err
		}
		if timeout > 0 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, timeout)
			defer cancel()
		}
		cmd, err := root.ExecuteContextC(ctx)
		if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
			err = fmt.Errorf("%w (time limit %s; set %s to change it)", err, timeout, TimeoutEnv)
		}
		if cmd != nil && cacheCommands[cmd.Name()] && h.autoClean != nil && ctx.Err() == nil {
			// a failing cleanup does not fail the command
			if _, _, cerr := h.autoClean(); cerr != nil {
				fmt.Fprintln(stderr, "warning: cache cleanup:", diag.Redact(cerr.Error()))
			}
		}
		return err
	}()
	if err != nil {
		fmt.Fprintln(stderr, "Error:", diag.Redact(err.Error()))
		return 1
	}
	return 0
}

func timeoutFromEnv() (time.Duration, error) {
	v, ok := os.LookupEnv(TimeoutEnv)
	if !ok || v == "" {
		return constants.DefaultTimeout, nil
	}
	if v == "0" {
		return 0, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("%s=%q: want a duration such as 90s or 15m, or 0 for no limit", TimeoutEnv, v)
	}
	return d, nil
}

// commandOptions are the flags shared by all commands.
type commandOptions struct {
	spec    string
	lock    string
	verbose bool
	debug   bool
}

func (o *commandOptions) addFlags(fs *pflag.FlagSet, render bool) {
	if render {
		fs.StringVar(&o.spec, "spec", "", "path of the spec file (default "+constants.DefaultSpecFile+")")
	}
	fs.StringVar(&o.lock, "lock", "", "path of the lock file (default <SPEC stem>.lock.yaml)")
	fs.BoolVarP(&o.verbose, "verbose", "v", false, "print progress messages to stderr")
	fs.BoolVarP(&o.debug, "debug", "d", false, "print debug messages to stderr and keep the workspace")
}

func (o *commandOptions) optionsResolve(spec, customOCI string, stderr io.Writer) kplan.ResolveOptions {
	return kplan.ResolveOptions{Spec: spec, Lock: defaultLockPath(o.lock, spec), CustomOCI: customOCI,
		Log:    diag.New(stderr, o.verbose, o.debug),
		Stderr: stderr}
}

func (o *commandOptions) optionsRender(top string, app string, stderr io.Writer, stdout io.Writer) kplan.RenderOptions {
	spec := o.spec
	if spec == "" {
		spec = constants.DefaultSpecFile
	}
	return kplan.RenderOptions{Top: top, App: app, Spec: spec, Lock: defaultLockPath(o.lock, spec),
		Log:    diag.New(stderr, o.verbose, o.debug),
		Stderr: stderr, Stdout: stdout}
}

func resolveCommand(stderr io.Writer, version string, h handlers) *cobra.Command {
	var o commandOptions
	var p prepareFlags
	var noPrepare, show, quiet bool
	customOCI := os.Getenv("CUSTOM_OCI")
	cmd := &cobra.Command{
		Use:   "resolve SPEC|DIR",
		Short: "Resolve sources, validate compatibility, write a lock file and prepare the checkout",
		Long: "Resolve the modules of SPEC, check that they agree, and write the lock file. Then, unless\n" +
			"--no-prepare is given, write the generated files into the checkout, as 'prepare' does: the\n" +
			"crs module with --crs, and, with --platform, the platform's handlers.k.\n\n" +
			"With --oci or CUSTOM_OCI, each oci module is taken from <oci>/<path of its URL>, the path\n" +
			"without the registry, else with fewer leading elements, down to <oci>/<last element>: the\n" +
			"first that has the version; else from its URL. The lock file records where it came from.\n\n" +
			"With a directory DIR, resolve every application spec (kplan.yaml of kind KPlan) in it and\n" +
			"below, each with its lock file next to it; e.g. after changing a spec that overlays below\n" +
			"it take settings from. Specs without a package (and none above) are bases for the ones\n" +
			"below: they are not resolved on their own.\n\n" +
			"It prints the lock file written with the application's package and version, and a note for\n" +
			"each module taken from CUSTOM_OCI (--quiet: none). With --show (or -v), it lists every module\n" +
			"it locked instead: name, version and source, the source marked (yellow on a terminal) where it\n" +
			"is not the one the specs name: from CUSTOM_OCI, or a mirror of KPLAN_SCHEMA_OCI,\n" +
			"KPLAN_SCHEMA_GIT or KPLAN_KCL_OCI.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			warnLocalIgnored(stderr, "resolve")
			resolve := func(specFile string, memo *source.Memo) error {
				opts := o.optionsResolve(specFile, customOCI, stderr)
				opts.Memo, opts.Show, opts.Quiet, opts.Colors = memo, show, quiet, diag.Colors(stderr)
				if !noPrepare {
					prepare := p.options(&o, specFile, stderr, version)
					opts.Prepare = &prepare
				}
				return h.resolve(cmd.Context(), opts)
			}
			if info, err := os.Stat(args[0]); err != nil || !info.IsDir() {
				return resolve(args[0], nil)
			}
			if o.lock != "" || p.crs != "" || p.platform != "" {
				return fmt.Errorf("--lock, --crs and --platform name the files of one spec: not with a directory")
			}
			specs, err := kplan.FindSpecs(args[0])
			if err != nil {
				return err
			}
			if len(specs) == 0 {
				return fmt.Errorf("no application spec with a package (%s of kind %s) in %s", constants.DefaultSpecFile, spec.KindKPlan, args[0])
			}
			// The specs mostly share their modules: each is downloaded once.
			memo, err := source.NewMemo()
			if err != nil {
				return err
			}
			defer memo.Close()
			var failed []string
			// each spec prints its lock file and package, or its error
			for _, s := range specs {
				if err := resolve(s, memo); err != nil {
					fmt.Fprintf(stderr, "Error: %s: %s\n", s, diag.Redact(err.Error()))
					failed = append(failed, s)
				}
			}
			if len(failed) > 0 {
				return fmt.Errorf("resolve failed for %s", strings.Join(failed, ", "))
			}
			return nil
		},
	}
	o.addFlags(cmd.Flags(), false)
	p.addFlags(cmd.Flags())
	cmd.Flags().BoolVar(&noPrepare, "no-prepare", false, "only write the lock file, not the generated files")
	cmd.Flags().BoolVar(&show, "show", false, "list the modules locked, with version and source (also with -v)")
	cmd.Flags().BoolVarP(&quiet, "quiet", "q", false, "no notes about modules taken from CUSTOM_OCI")
	cmd.Flags().StringVar(&customOCI, "oci", customOCI, "OCI base searched first for oci modules (default: $CUSTOM_OCI)")
	cmd.MarkFlagsMutuallyExclusive("no-prepare", "crs")
	cmd.MarkFlagsMutuallyExclusive("no-prepare", "platform")
	return cmd
}

func renderCommand(stdout, stderr io.Writer, version string, h handlers) *cobra.Command {
	var o commandOptions
	cmd := &cobra.Command{
		Use:   "render TOPDIR APP",
		Short: "Render an application using the locked dependencies",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			warnLocalIgnored(stderr, "render")
			opts := o.optionsRender(args[0], args[1], stderr, stdout)
			opts.Version = version
			return h.render(cmd.Context(), opts)
		},
	}
	o.addFlags(cmd.Flags(), true)
	return cmd
}

func runCommand(stdout, stderr io.Writer, version string, h handlers) *cobra.Command {
	var o commandOptions
	var opts kplan.RunOptions
	opts.Packages = os.Getenv(kplan.LocalPackagesEnv)
	opts.CustomOCI = os.Getenv("CUSTOM_OCI")
	cmd := &cobra.Command{
		Use:   "run PATH",
		Short: "Render an application from its spec, for tests while editing, and print its manifests",
		Long: "Render the application PATH (its directory, or its main.k) from its spec, as 'kcl run PATH'\n" +
			"would, and print the manifests. The lock file is used if it is current for the spec, else\n" +
			"the modules the spec names are fetched (and kept for the next run until the spec changes;\n" +
			"--refresh fetches them again). 'run' writes no lock file.\n\n" +
			"'run' writes the application's kcl.mod next to its spec, pointing into a workspace in\n" +
			"kplan's cache that stays: afterwards 'kcl run' and the KCL language server work on the\n" +
			"application, until its spec changes. The kcl.mod is not to be committed. A package from a\n" +
			"path source is used in place: edits show up in the next 'kcl run'.\n\n" +
			"Local checkouts replace published modules, e.g. a package version not yet published:\n" +
			"--packages takes a package library and finds the spec's package in it by name and category\n" +
			"(default: $" + kplan.LocalPackagesEnv + "), --package a package directory, --platform a platform\n" +
			"directory. Each is reported on stderr. With --oci or CUSTOM_OCI, oci modules are looked up\n" +
			"there first, as by 'resolve'.\n\n" +
			"For developing modules, $" + kplan.LocalEnv + " replaces any of them with local checkouts:\n" +
			"<tag>:<path>[,<tag>:<path>...], tags schema, engine, platform, packages, handlers and auto\n" +
			"(a directory searched for all of them, e.g. auto:~/kplan for checkouts in ~/kplan). The\n" +
			"options above win. The checkouts are copied for each run: edits show up in the next run.\n" +
			"'resolve', 'render' and 'versions' ignore " + kplan.LocalEnv + ".",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.Path = args[0]
			opts.Spec = o.spec
			if opts.Spec == "" {
				opts.Spec = constants.DefaultSpecFile
			}
			opts.Lock = defaultLockPath(o.lock, opts.Spec)
			opts.Log = diag.New(stderr, o.verbose, o.debug)
			opts.Stderr, opts.Stdout, opts.Version = stderr, stdout, version
			local, err := kplan.ParseLocal(os.Getenv(kplan.LocalEnv))
			if err != nil {
				return err
			}
			opts.Local, opts.ColorNotes = local, diag.Colors(stderr)
			return h.run(cmd.Context(), opts)
		},
	}
	o.addFlags(cmd.Flags(), true)
	cmd.Flags().StringVar(&opts.Packages, "packages", opts.Packages, "package library whose package replaces the spec's (default: $"+kplan.LocalPackagesEnv+")")
	cmd.Flags().StringVar(&opts.Package, "package", "", "package directory replacing the spec's package")
	cmd.Flags().StringVar(&opts.Platform, "platform", "", "platform directory replacing the spec's platform")
	cmd.Flags().StringVar(&opts.CustomOCI, "oci", opts.CustomOCI, "OCI base searched first for oci modules (default: $CUSTOM_OCI)")
	cmd.Flags().BoolVar(&opts.Refresh, "refresh", false, "fetch the modules again, even if the spec has not changed")
	return cmd
}

func packageTestCommand(stdout, stderr io.Writer, version string, h handlers) *cobra.Command {
	var o commandOptions
	var opts kplan.RunOptions
	opts.Packages = os.Getenv(kplan.LocalPackagesEnv)
	opts.CustomOCI = os.Getenv("CUSTOM_OCI")
	cmd := &cobra.Command{
		Use:   "package-test PATH",
		Short: "Run the tests of the package of a test instance",
		Long: "Run the tests (*_test.k) of the package of the application PATH, a test instance of the\n" +
			"package (its directory, or its main.k), with 'kcl test', against the modules the instance is\n" +
			"rendered with: prepared as by 'run' (the lock if it is current, else the spec; --package,\n" +
			"--packages, --platform and $" + kplan.LocalEnv + " replace modules as for 'run'). The package needs no kcl.mod:\n" +
			"its tests run in a test root in kplan's cache; nothing is written into the checkout.\n" +
			"A package without tests is reported; failing tests make the command fail.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.Path = args[0]
			opts.Spec = o.spec
			if opts.Spec == "" {
				opts.Spec = constants.DefaultSpecFile
			}
			opts.Lock = defaultLockPath(o.lock, opts.Spec)
			opts.Log = diag.New(stderr, o.verbose, o.debug)
			opts.Stderr, opts.Stdout, opts.Version = stderr, stdout, version
			local, err := kplan.ParseLocal(os.Getenv(kplan.LocalEnv))
			if err != nil {
				return err
			}
			opts.Local, opts.ColorNotes = local, diag.Colors(stderr)
			return h.pkgTest(cmd.Context(), opts)
		},
	}
	o.addFlags(cmd.Flags(), true)
	cmd.Flags().StringVar(&opts.Packages, "packages", opts.Packages, "package library whose package replaces the spec's (default: $"+kplan.LocalPackagesEnv+")")
	cmd.Flags().StringVar(&opts.Package, "package", "", "package directory replacing the spec's package")
	cmd.Flags().StringVar(&opts.Platform, "platform", "", "platform directory replacing the spec's platform")
	cmd.Flags().StringVar(&opts.CustomOCI, "oci", opts.CustomOCI, "OCI base searched first for oci modules (default: $CUSTOM_OCI)")
	cmd.Flags().BoolVar(&opts.Refresh, "refresh", false, "fetch the modules again, even if the spec has not changed")
	return cmd
}

func describeCommand(stdout, stderr io.Writer, version string, h handlers) *cobra.Command {
	var o commandOptions
	var opts kplan.DescribeOptions
	var output string
	opts.Packages = os.Getenv(kplan.LocalPackagesEnv)
	opts.CustomOCI = os.Getenv("CUSTOM_OCI")
	cmd := &cobra.Command{
		Use:   "describe PATH|PACKAGE_DIR|URL:VERSION",
		Short: "Describe a package: what an instance of it needs and can configure",
		Long: "Describe the package of the application PATH (its directory, or its main.k), a package\n" +
			"directory (or its kplan.yaml), or the package URL:VERSION (an OCI repository) for the platform\n" +
			"of the application spec in the current directory or above (or of --platform): its version and\n" +
			"source, the metadata it declares at the top of its module (owner, contact, description,\n" +
			"storage requirements to bind, custom resource handlers, each with whether the platform\n" +
			"provides it) and its configuration schemas with their comments. The modules are fetched as\n" +
			"by 'run'; nothing is written into the checkout. --package, --packages, --platform and $" + kplan.LocalEnv + " replace modules as for 'run'.\n" +
			"A package directory needs no platform: without one, its metadata is evaluated with the newest\n" +
			"schema compatible with the version it is written for and a stand-in engine, and the toolchain\n" +
			"and whether the platform provides its handlers are left out.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			switch output {
			case "text":
			case "yaml":
				opts.YAML = true
			default:
				return fmt.Errorf("--output %q: want text or yaml", output)
			}
			opts.Target = args[0]
			opts.Colors = !opts.YAML && diag.Colors(stdout)
			opts.Spec = o.spec
			if opts.Spec == "" {
				opts.Spec = constants.DefaultSpecFile
			}
			opts.Lock = defaultLockPath(o.lock, opts.Spec)
			opts.Log = diag.New(stderr, o.verbose, o.debug)
			opts.Stderr, opts.Stdout, opts.Version = stderr, stdout, version
			local, err := kplan.ParseLocal(os.Getenv(kplan.LocalEnv))
			if err != nil {
				return err
			}
			opts.Local, opts.ColorNotes = local, diag.Colors(stderr)
			return h.describe(cmd.Context(), opts)
		},
	}
	o.addFlags(cmd.Flags(), true)
	cmd.Flags().StringVarP(&output, "output", "o", "text", "output format: text or yaml")
	cmd.Flags().StringVar(&opts.Packages, "packages", opts.Packages, "package library whose package replaces the spec's (default: $"+kplan.LocalPackagesEnv+")")
	cmd.Flags().StringVar(&opts.Package, "package", "", "package directory replacing the spec's package")
	cmd.Flags().StringVar(&opts.Platform, "platform", "", "platform directory replacing the spec's platform")
	cmd.Flags().StringVar(&opts.CustomOCI, "oci", opts.CustomOCI, "OCI base searched first for oci modules (default: $CUSTOM_OCI)")
	cmd.Flags().BoolVar(&opts.Refresh, "refresh", false, "fetch the modules again, even if the spec has not changed")
	return cmd
}

func pushCommand(stdout, stderr io.Writer, h handlers) *cobra.Command {
	var o commandOptions
	cmd := &cobra.Command{
		Use:   "push DIR REPOSITORY",
		Short: "Publish a KCL module to an OCI registry, as 'kcl mod push' does",
		Long: "Publish the KCL module in DIR (its kcl.mod names it, with its version) as\n" +
			"REPOSITORY:<version>, in the format of 'kcl mod push': one layer <name>_<version>.tgz.\n" +
			"Registry credentials as for fetching: from the Docker config file, and without them\n" +
			"where its credential helper fails (e.g. over ssh). Prints the reference and digest.",
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			return h.push(cmd.Context(), kplan.PushOptions{Dir: args[0], Repository: args[1],
				Log: diag.New(stderr, o.verbose, o.debug), Stdout: stdout})
		},
	}
	cmd.Flags().BoolVarP(&o.verbose, "verbose", "v", false, "print progress messages to stderr")
	cmd.Flags().BoolVarP(&o.debug, "debug", "d", false, "print debug messages to stderr")
	return cmd
}

func platformCommand(stdin io.Reader, stdout io.Writer, h handlers) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "platform",
		Short: "Build platforms from layered directories",
		Long: "A platform is a directory whose kplan.yaml (kind KPlanPlatform) has a version; the directories\n" +
			"above it with a kplan.yaml of that kind and no version are its bases. Building merges them, top\n" +
			"down: their *.k files and subdirectories (shared code), a lower layer replacing an upper one's\n" +
			"files, and their kplan.yaml, a lower layer replacing an upper one's values (spec.toolchains as a\n" +
			"whole). A platform is published as <base>/platforms/<name>: name is set in its kplan.yaml, else\n" +
			"its directory's name. Run and describe merge a platform from a path source themselves.",
	}
	build := &cobra.Command{
		Use:   "build DIR OUT",
		Short: "Merge the platform in DIR with its bases into OUT, ready to push",
		Long: "Merge the platform in DIR with its bases into OUT, which must not exist or be empty: the merged\n" +
			"kplan.yaml (checked as a platform), a kcl.mod of the module platform at the platform's version,\n" +
			"and the files of the layers. Hidden directories, apps/, build/, docs/ and directories with a file\n" +
			"DO_NOT_PUBLISH are left out, and so are, in the bases, the directories of other platforms.",
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			return h.platformBuild(kplan.PlatformBuildOptions{Dir: args[0], Out: args[1], Stdout: stdout})
		},
	}
	list := &cobra.Command{
		Use:   "list [DIR]",
		Short: "List the platforms in DIR (default: the current directory) and below",
		Long: "Print the platforms in DIR and below, one per line: name, version and directory. Fails if a\n" +
			"name is no valid path component of a registry, or two platforms have the same name.",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir := "."
			if len(args) == 1 {
				dir = args[0]
			}
			return h.platformList(kplan.PlatformListOptions{Dir: dir, Stdout: stdout})
		},
	}
	var dir string
	affected := &cobra.Command{
		Use:   "affected [FILE...]",
		Short: "List the platforms that a change of the files changes",
		Long: "Print the names of the platforms in DIR (--dir, default: the current directory) and below that a\n" +
			"change of the files changes: a kplan.yaml of one of their layers, or a file their build takes. The\n" +
			"files are relative to the current directory, read from standard input (one per line) if none is\n" +
			"given, e.g. git diff --name-only main... | kplan platform affected. A deleted file counts by its path.",
		RunE: func(cmd *cobra.Command, args []string) error {
			files := args
			if len(files) == 0 {
				data, err := io.ReadAll(stdin)
				if err != nil {
					return err
				}
				files = strings.Split(string(data), "\n")
			}
			return h.platformAff(kplan.PlatformAffectedOptions{Dir: dir, Files: files, Stdout: stdout})
		},
	}
	affected.Flags().StringVarP(&dir, "dir", "C", ".", "directory to search for platforms")
	cmd.AddCommand(build, list, affected)
	return cmd
}

// prepareFlags are the flags of prepare that resolve shares.
type prepareFlags struct {
	crs, platform string
}

func (p *prepareFlags) addFlags(fs *pflag.FlagSet) {
	fs.StringVar(&p.crs, "crs", "", "directory of the crs module to write (default: none)")
	fs.StringVar(&p.platform, "platform", "", "platform module to write handlers.k into")
}

func (p *prepareFlags) options(o *commandOptions, spec string, stderr io.Writer, version string) kplan.PrepareOptions {
	return kplan.PrepareOptions{
		Spec: spec, Lock: defaultLockPath(o.lock, spec), CRS: p.crs, Platform: p.platform,
		Log: diag.New(stderr, o.verbose, o.debug), Stderr: stderr, Version: version,
	}
}

func prepareCommand(stderr io.Writer, version string, h handlers) *cobra.Command {
	var o commandOptions
	var p prepareFlags
	var check bool
	cmd := &cobra.Command{
		Use:   "prepare SPEC",
		Short: "Write the generated crs module (and handlers.k) into a checkout, from the lock file",
		Long: "Write the files kplan generates from the platform's custom resource handlers into a\n" +
			"checkout, for developers: with --crs, the crs module with the handlers' schemas and, with\n" +
			"--platform, the platform's handlers.k. The modules come from the workspace render uses\n" +
			"for the lock. Package authors need neither: 'run' generates them in its workspace.\n" +
			"'resolve' does this too; use 'prepare' when the lock file exists already, e.g. after a\n" +
			"clone, or when the module cache was removed.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			opts := p.options(&o, args[0], stderr, version)
			opts.Check = check
			return h.prepare(cmd.Context(), opts)
		},
	}
	o.addFlags(cmd.Flags(), false)
	p.addFlags(cmd.Flags())
	cmd.Flags().BoolVar(&check, "check", false, "write nothing; fail if the files are missing or were generated from another lock")
	return cmd
}

func versionsCommand(stdout, stderr io.Writer, h handlers) *cobra.Command {
	var verbose, debug, offline, reverse, provenance bool
	var dirs []string
	customOCI := os.Getenv("CUSTOM_OCI")
	options := func(components []string) versions.Options {
		d := dirs
		if len(d) == 0 {
			d = []string{"."}
		}
		return versions.Options{Dirs: d, Components: components, Offline: offline, CustomOCI: customOCI, Reverse: reverse,
			All: verbose, Provenance: provenance,
			Colors: diag.Colors(stdout), Log: diag.New(stderr, verbose, debug), Stdout: stdout, Stderr: stderr}
	}
	cmd := &cobra.Command{
		Use:   "versions",
		Short: "Check and update the versions modules and application specs refer to",
		Long: "Find the kplan.yaml files (manifests and application specs) and the schema's kcl.mod in the\n" +
			"checkouts (--dir, default: the current directory), and compare the versions they refer to with\n" +
			"the referenced modules: the version of the module checked out there, else the latest version\n" +
			"published at its URL (OCI or git tags) or, for OCI sources, in CUSTOM_OCI/<module name>. A module\n" +
			"is named by the last element of its URL (the schema: schema). Hidden directories and build,\n" +
			"dist, testdata, node_modules and vendor are skipped; below a package, only its own kplan.yaml\n" +
			"counts.\n\n" +
			"A COMPONENT is a module or application spec, named by its directory (or one above it), the\n" +
			"directory's last element, or the module's name.",
	}
	check := &cobra.Command{
		Use:   "check [COMPONENT...]",
		Short: "List the components that are not released or have references that are not current",
		Long: "Check the components (default: all): application specs, packages, platforms, handlers, engines\n" +
			"and the schema, each for whether it is released (tagged, unchanged since and pushed) and its\n" +
			"references that differ from the referenced module's version, as \"module REFERENCED / CURRENT\"\n" +
			"(the order of update, \"module REFERENCED -> CURRENT\").\n" +
			"Lists only the components that are not ok; --verbose lists all. Fails if a reference is outdated.",
		RunE: func(cmd *cobra.Command, args []string) error {
			warnLocalIgnored(stderr, "versions")
			return h.check(cmd.Context(), options(args))
		},
	}
	var dryRun bool
	update := &cobra.Command{
		Use:   "update [COMPONENT...]",
		Short: "Set the references of the components to the referenced modules' current versions",
		Long: "Set every reference of the components (default: all) to the version of the module checked out,\n" +
			"else to its latest published version. Only the version in each file changes; comments and\n" +
			"layout stay. Lists the components whose references change; --verbose lists all.",
		RunE: func(cmd *cobra.Command, args []string) error {
			warnLocalIgnored(stderr, "versions")
			opts := options(args)
			opts.DryRun = dryRun
			return h.update(cmd.Context(), opts)
		},
	}
	update.Flags().BoolVarP(&dryRun, "dry-run", "n", false, "print what would change, change nothing")
	for _, c := range []*cobra.Command{check, update} {
		c.Flags().StringArrayVarP(&dirs, "dir", "C", nil, "checkout to search (repeatable; default: the current directory)")
		c.Flags().BoolVar(&offline, "offline", false, "compare with checked out modules only; do not look up published versions")
		c.Flags().StringVar(&customOCI, "oci", customOCI, "OCI base also searched for published versions (default: $CUSTOM_OCI)")
		c.Flags().BoolVar(&reverse, "rev", false, "list the schema first and application specs last")
		c.Flags().BoolVarP(&verbose, "verbose", "v", false, "list every component, also those that are ok or unchanged")
		c.Flags().BoolVar(&provenance, "provenance", false, "print where each version comes from to stderr")
		c.Flags().BoolVarP(&debug, "debug", "d", false, "print debug messages to stderr")
	}
	var latest, listVerbose, listDebug bool
	listOCI := os.Getenv("CUSTOM_OCI")
	list := &cobra.Command{
		Use:   "list DIR|URL",
		Short: "List the versions published of a package, a platform or any OCI repository",
		Long: "Print the versions published in an OCI registry, newest first: of the package or platform in DIR,\n" +
			"published below --oci (default: $CUSTOM_OCI) as <oci>/packages/<category>/<name> or\n" +
			"<oci>/platforms/<name>, or of the repository at URL (registry/repository, e.g.\n" +
			"ghcr.io/kplan-k8s/platforms/reference). Tags that are no release version are left out.\n" +
			"Credentials as for fetching: from the Docker config file.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return h.list(cmd.Context(), versions.ListOptions{Target: args[0], CustomOCI: listOCI, Latest: latest,
				Log: diag.New(stderr, listVerbose, listDebug), Stdout: stdout})
		},
	}
	list.Flags().BoolVar(&latest, "latest", false, "print only the newest version")
	list.Flags().StringVar(&listOCI, "oci", listOCI, "OCI base a package or platform directory is published below (default: $CUSTOM_OCI)")
	list.Flags().BoolVarP(&listVerbose, "verbose", "v", false, "print the repository to stderr")
	list.Flags().BoolVarP(&listDebug, "debug", "d", false, "print debug messages to stderr")
	cmd.AddCommand(check, update, list)
	return cmd
}

func cacheCommand(stdout io.Writer, h handlers) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "cache",
		Short: "Manage kplan's cache",
	}
	var days int
	var all, dryRun bool
	clean := &cobra.Command{
		Use:   "clean",
		Short: "Remove cache entries that have not been used for a while",
		Long: "Remove the entries of kplan's cache ($" + workspace.CacheDirEnv + ") that no command has used for a\n" +
			"while: lock workspaces (platform, engine, schema and their dependencies) and package versions\n" +
			"after $" + workspace.ModulesDaysEnv + " days (default " + fmt.Sprint(workspace.DefaultModulesDays) + "), the state of 'run',\n" +
			"'describe' and 'package-test' per application after $" + workspace.StateDaysEnv + " days (default\n" +
			fmt.Sprint(workspace.DefaultStateDays) + "); 0 keeps them. Leftovers of interrupted commands go after a day. What is\n" +
			"removed is downloaded again when it is used.\n\n" +
			"resolve, render, run, describe, package-test and prepare clean the cache themselves, at most\n" +
			"once a day, unless both settings are 0.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			var limits workspace.Limits
			switch {
			case all:
				limits.All = true
			case cmd.Flags().Changed("days"):
				if days < 1 {
					return fmt.Errorf("--days %d: want 1 or more (--all removes everything)", days)
				}
				limits.ModulesDays, limits.StateDays = days, days
			default:
				var err error
				if limits, err = workspace.LimitsFromEnv(); err != nil {
					return err
				}
			}
			res, err := h.clean(limits, dryRun)
			writeCleanResult(stdout, res, dryRun)
			return err
		},
	}
	clean.Flags().IntVar(&days, "days", 0, "remove the entries unused for more than this many days, of all kinds")
	clean.Flags().BoolVar(&all, "all", false, "remove all entries")
	clean.Flags().BoolVarP(&dryRun, "dry-run", "n", false, "print what would be removed, remove nothing")
	clean.MarkFlagsMutuallyExclusive("days", "all")
	cmd.AddCommand(clean)
	return cmd
}

// writeCleanResult prints the entries a cleanup removed (dry: would remove), the oldest
// first, and their size.
func writeCleanResult(w io.Writer, res workspace.CleanResult, dry bool) {
	verb := "removed"
	if dry {
		verb = "would remove"
	}
	for _, e := range res.Removed {
		rel, err := filepath.Rel(res.Root, e.Dir)
		if err != nil {
			rel = e.Dir
		}
		fmt.Fprintf(w, "%s %s %s (last used %s, %s)\n", verb, e.Kind, filepath.ToSlash(rel), e.LastUsed.Format("2006-01-02"), formatSize(e.Size))
	}
	if len(res.Removed) == 0 {
		fmt.Fprintf(w, "%s: nothing to remove\n", res.Root)
		return
	}
	fmt.Fprintf(w, "%s: %s %d entries, %s\n", res.Root, verb, len(res.Removed), formatSize(res.Bytes()))
}

func formatSize(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GiB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KiB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}

// defaultLockPath returns <spec stem>.lock.yaml.
func defaultLockPath(lock_opt string, spec string) string {
	if lock_opt != "" {
		return filepath.Clean(lock_opt)
	}
	if spec[len(spec)-1] == '/' {
		return filepath.Join(filepath.Clean(filepath.Dir(spec)), constants.DefaultLockFile)
	} else {
		clean := filepath.Clean(spec)
		name := filepath.Base(clean)
		lock_name := name + ".lock"
		if i := strings.LastIndex(name, "."); i > 0 {
			lock_name = string(name[:i]) + ".lock" + string(name[i:])
		}
		return filepath.Join(filepath.Dir(clean), lock_name)
	}
}

// warnLocalIgnored warns that command takes no checkouts of KPLAN_LOCAL, if it is set.
func warnLocalIgnored(stderr io.Writer, command string) {
	if strings.TrimSpace(os.Getenv(kplan.LocalEnv)) != "" {
		fmt.Fprintf(stderr, "warning: %s is ignored by %s, which takes published modules only\n", kplan.LocalEnv, command)
	}
}
