# kplan

**KPlan** is a package manager for Kubernetes, built around the different people who use it.
  Application developers package their application once, without piling up options to adapt it
  to every environment. Platform owners describe their platform separately. An opinionated
  engine combines the two into Kubernetes manifests at deploy time, ready for a GitOps tool
  such as Argo CD.

`kplan` is the CLI tool turning application packages into Kubernetes manifests, based on instance-specific configuration and platform-specific infrastructure and services. It can be used directly in an ArgoCD Config Management Plugin and supports application owners during package development.

It provides three commands:

- **`resolve`** (release time) resolves the module references for an application,
  specified in its `kplan.yaml` (package, platform, engine, schema and the engine's KCL dependencies), chooses the platform's
  toolchain for the package's schema version (see [Platforms and toolchains](#platforms-and-toolchains)), and writes
  a **lock file** that pins every module by digest. The lock file guarantees reproducibility
  of deployments.
- **`render`** (deploy time, typically as part of the GitOps stage, e.g. an Argo CD Config
  Management Plugin) finds the relevant lock file, downloads the locked modules, verifies their digests, wires them together with generated `kcl.mod` files and runs `kcl run`.
- **`prepare`** (development time) builds the handler specification and the schema module if
  the package requires custom resources not directly supported by the main KPlan system.

## Usage

```sh
kplan resolve SPEC|DIR [--lock FILE] [--crs DIR] [--platform DIR] [--no-prepare] [--oci BASE] [--show] [-q] [-v] [-d]
kplan render TOP APP [--spec kplan.yaml] [--lock FILE] [-v] [-d]
kplan run PATH [--spec kplan.yaml] [--lock FILE] [--packages LIB] [--package DIR] [--platform DIR] [--oci BASE] [--refresh] [-v] [-d]
kplan describe PATH|PACKAGE_DIR|URL:VERSION [--spec kplan.yaml] [--lock FILE] [--packages LIB] [--package DIR] [--platform DIR] [--oci BASE] [--refresh] [-o text|yaml] [-v] [-d]
kplan package-test PATH [--spec kplan.yaml] [--lock FILE] [--packages LIB] [--package DIR] [--platform DIR] [--oci BASE] [--refresh] [-v] [-d]
kplan prepare SPEC [--lock FILE] [--crs DIR] [--platform DIR] [--check] [-v] [-d]
kplan versions check [COMPONENT...] [-C DIR]... [--oci BASE] [--offline] [--rev] [--provenance] [-v] [-d]
kplan versions update [COMPONENT...] [-C DIR]... [--oci BASE] [--offline] [--rev] [--dry-run] [--provenance] [-v] [-d]
kplan versions list DIR|URL [--oci BASE] [--latest] [-v] [-d]
kplan push DIR REPOSITORY [-v] [-d]
kplan platform build DIR OUT
kplan platform list [DIR]
kplan platform affected [FILE...] [-C DIR]
kplan cache clean [--days N | --all] [--dry-run]
kplan --version
```

| Parameter | Meaning |
|---|---|
| `SPEC` | The application spec. Default `./kplan.yaml`. |
| `DIR` | `resolve`: every application spec in the directory and below, each with its lock file next to it; bases (specs without a package) are skipped. Each module is downloaded once. |
| `TOP` | The directory of the git repository checkout. |
| `APP` | The application to render, path to directory in git repo. |
| `PATH` | `run`: the application to render, its directory or `main.k`. |
| `DIR`, `REPOSITORY` | `push`: the KCL module to publish, and the OCI repository (`registry/path`, without tag) to publish it to. |


| Flag | Meaning |
|---|---|
| `--lock` | The lock file. Default `<SPEC stem>.lock.yaml`, e.g. `kplan.lock.yaml`. |
| `--oci` | `resolve`, `run`: OCI base searched first for oci modules (see below). Default: the environment variable `CUSTOM_OCI`. |
| `--packages`, `--package`, `--platform` | `run`: local checkouts replacing published modules (see below). |
| `--refresh` | `run`: fetch the modules again, even if the spec has not changed since the last run. |
| `--show` | `resolve`: list every module it locked on stderr, with version and source; sources other than the spec's are marked (`CUSTOM_OCI`, `KPLAN_SCHEMA_OCI`, `KPLAN_SCHEMA_GIT`, `KPLAN_KCL_OCI`). |
| `-q`, `--quiet` | `resolve`: no notes about modules taken from `CUSTOM_OCI`. |
| `-v`, `--verbose` | Progress messages on stderr; for `resolve`, also the list of `--show`. |
| `-d`, `--debug` | Debug messages on stderr (tool calls and their output); keeps the workspace in `$TMPDIR/kplan-debug`. |

Flags may follow the parameters.

The exit status is 0 on success and 1 on any error; errors and all diagnostics go to stderr.

`resolve` prints, for each spec, the lock file it wrote with the application's package and its
version, e.g. `apps/broker/kplan.lock.yaml: messaging/mosquitto 2.0.22` (`(CUSTOM_OCI)` if the
package comes from there); with `--show`, the list of all modules instead. A spec that fails prints `Error: <spec>: ...`.

`render` uses the spec nearest above `APP`. It places each locked module in a workspace
(`schema/`, `platform/`, `engine/`, one directory per dependency and handler) in
`$KPLAN_CACHEDIR` (default `$XDG_CACHE_HOME/kplan`, else `~/.cache/kplan`, on macOS
`~/Library/Caches/kplan`), writes the modules'
`kcl.mod` files and the application's `kcl.mod` next to the spec, and runs `kcl run TOP/APP`.
`kcl`'s warnings are passed through to stderr.

The workspace is cached and shared by all applications on the same platform, engine and schema;
package versions are cached next to it. `import packages.<name>` imports the package's
directory: all its `.k` files, as for a package spread over several files.

`run PATH` replaces `kcl run` while you edit an application: it renders `PATH` from its spec and
prints the manifests (`kplan run apps/web`). `render` is what Argo CD runs, strictly from the
lock file; `run` is for developers:

- **The spec, not necessarily the lock.** A lock file that is current for the spec is used. Else
  the modules the spec names are fetched (a lock that is not current gets a note), and kept for
  the next run until the spec changes (`--refresh` fetches them again). `run` writes no lock
  file, and `enforceLocks` and `KPLAN_REQUIRE_LOCK` do not apply to it.
- **A lasting `kcl.mod`.** `run` writes the application's `kcl.mod` next to its spec, starting
  with `# Generated by kplan run`, pointing into a workspace in the cache that stays:
  afterwards plain `kcl run` and the KCL language server work on the application, until its
  spec changes. The file depends on the machine; do not commit it.
- **Local packages in place.** A package from a `path` source is used in place: edits show up
  in the next `kcl run`. A package has no `kcl.mod` with dependencies (`run` warns about one).
- **Local checkouts for published modules**, e.g. a package version not published yet:
  `--packages LIB` takes a package library and finds the spec's package in it (a `kplan.yaml`
  of kind `KPlanPackage` whose `name`, else its directory's, is the last element of the
  package URL, and whose `category`, if any, ends the URL's path before the name; `apps/` and `build/` are not
  searched); default: `$KPLAN_LOCAL_PACKAGES`. `--package DIR` takes a package directory,
  `--platform DIR` a platform checkout. Each is reported on stderr with its version.
- **Developing modules: `KPLAN_LOCAL`.** One variable replaces any published module with a local
  checkout, e.g. set once for the wrapper's checkouts:

  ```sh
  export KPLAN_LOCAL=auto:~/projects/kplan
  kplan run apps/hello      # note: engine 0.1.10 from ~/projects/kplan/engine/engine (KPLAN_LOCAL), the platform names 0.1.9
  ```

  The value is `<tag>:<path>[,<tag>:<path>...]` (split at the first `:`; a leading `~` is the
  home directory; relative paths are relative to the current directory):

  | Tag | Path | Replaces |
  |---|---|---|
  | `schema` | the module, or a directory with it in `schema/` | the platform's schema |
  | `engine` | the module, or a directory with it in `engine/` (the engine's checkout) | the platform's engine |
  | `platform` | a platform checkout | the spec's platform, whatever its name |
  | `packages` | a package library (repeatable, searched in order) | the spec's package, as `--packages` |
  | `handlers` | a handler checkout, or a directory with several (repeatable) | the platform's handlers, by the name in their `kcl.mod` |
  | `auto` | a directory with checkouts, e.g. the wrapper's | all of them, found up to two levels down |

  `auto` finds the checkouts up to two levels down, skipping hidden directories, `build`,
  `tests`, `docs`, `examples` and `apps*`. Two candidates for a module the spec needs are an
  error; a tag names the one to take. The options win over tags, tags over `auto`. Only modules with an oci or
  git source are replaced (a `path` source is local already), each reported on stderr with its
  version. Unknown tags, missing directories and a second `auto`, `schema`, `engine` or
  `platform` are errors.

  The checkouts are copied into the application's workspace for each run, so an edit shows up in the next `kplan run`; a plain `kcl run` sees edits of
  the package only. With `KPLAN_LOCAL`, `run` resolves the spec instead of using its lock file
  and leaves the lock file alone. `describe` and `package-test` take it too; `resolve`,
  `render` and `versions` ignore it with a warning: a lock file pins published modules, and CI
  and Argo CD never depend on a developer's checkouts. Dependencies of the engine and handlers
  (KCL modules such as `k8s`) are still fetched.

`push DIR REPOSITORY` publishes the KCL module in `DIR` as `REPOSITORY:<version>`, the version
of its `kcl.mod`, in the format of `kcl mod push`; the same files give the same digest.
Credentials come from the Docker config file (`DOCKER_CONFIG`). It prints `pushed <repository>:<version>@<digest>`.

A spec taking its package or platform from its own repository (`path` sources) pins them by
its commit; changes in the checkout need no new `resolve`.

### Platforms and toolchains

A package is written for a schema version (`spec.schema.version` of its `kplan.yaml`) and
renders with any schema compatible with it. A platform offers one or more **toolchains**: an
engine with the platform settings written for it and its handlers. `resolve` chooses the
toolchain for the package and records it in the lock file; `render` uses the lock only.

```yaml
apiVersion: kplan.io/v1alpha2
kind: KPlanPlatform
version: 0.3.0
spec:
  toolchains:
    - engine: { type: oci, url: ghcr.io/kplan-k8s/engine, version: 0.2.3 }
      schema: { version: 0.2.0 }       # the schema version the settings are written for
      path: settings/0.2               # the settings module: prod.k, test.k, ...
      handlers: { ... }
      dependencies:                    # modules inside the platform the settings use
        shared: { url: settings/shared }
    - engine: { type: oci, url: ghcr.io/kplan-k8s/engine, version: 0.1.24 }
      schema: { version: 0.1.17 }
      path: settings/0.1
```

- **Range of a toolchain:** the schema versions from `compatible.packages` of the engine's schema
  (its `kplan.yaml`, kind `KPlanSchema`) up to the schema version of the engine. A schema without
  that manifest renders its own version only. The settings' schema version must lie between
  `compatible.settings` and the engine's schema version.
- **Choice:** of the toolchains whose range contains the package's schema version, the one with
  the newest engine, wherever it is in the list. A toolchain whose range a newer engine covers is
  never chosen; `resolve` warns about it. Handlers follow the package's rule and must have a
  handler API the engine supports.
- **Lock:** the platform is locked by digest as usual, which pins the list and every
  toolchain's settings; its entry has `toolchain: <n>` (1 for the first), next to the chosen
  engine, schema and handlers. The engines of the other toolchains are only read to choose.
- **Settings module:** applications import `platform.<file>` as before: the module `platform` is
  the toolchain's `path`, with `handlers.k` generated there. `dependencies` are KCL modules inside
  the platform (`type: path`, the default, relative to its `kplan.yaml`); other sources and paths
  leaving the platform are refused. Each gets a `kcl.mod` depending on the schema, which is
  that of the chosen toolchain: a shared module using schema types must work with every
  toolchain's.
- **Errors** say what to upgrade, e.g. `the package needs schema 0.2.4; platform 0.3.0 renders at
  most 0.2.3, with toolchain 1 (engine 0.2.3): upgrade the platform`.

A platform of `apiVersion: kplan.io/v1alpha1` (`spec.schema`, `spec.engine`, `spec.handlers`)
is one toolchain: the platform module itself.

### Platforms from layered directories

One repository can hold several platforms, e.g. one per cluster, sharing what they have in
common ([design](https://github.com/kplan-k8s/engine/blob/main/docs/concepts/platform-layers.md)):

```
kplan.yaml          base: kind KPlanPlatform, no version; e.g. the toolchains of all platforms
settings.k          shared settings and code (*.k files, subdirectories)
prod/kplan.yaml     platform prod: a version; inherits the rest
lab/kplan.yaml      platform lab: a version and toolchains of its own, e.g. an older engine
lab/settings.k      replaces the base's settings.k
```

- **A platform** is a directory whose `kplan.yaml` (kind `KPlanPlatform`) has a `version`. The
  directories above it with a `kplan.yaml` of that kind and no version are its **bases**; a
  platform has no platforms or bases below it.
- **Its name** is `name` in its `kplan.yaml`, else its directory's; it is published as
  `<base>/platforms/<name>`. A name is a path component of a registry: lowercase letters and
  digits, separated by `.`, `_` or `-`.
- **Merging,** top down: the `*.k` files and the subdirectories of each layer (not hidden ones,
  `apps/`, `build/`, `docs/`, those with a file `DO_NOT_PUBLISH`, nor, in a base, the directories of other
  platforms), a lower layer's file replacing an upper one's; the values of their `kplan.yaml`, a
  lower layer's replacing an upper one's, each value of `spec` as a whole (`toolchains` is one
  list). `apiVersion` and `kind` are the same in every layer; `version` and `name` are the
  platform's own.
- **`kplan platform build DIR OUT`** writes the merged platform, ready for `kplan push`: the merged
  `kplan.yaml` in today's flat format (checked as a platform), a `kcl.mod` of the module `platform`
  at the platform's version and the layers' files. Any kplan renders a published one.
- **`kplan platform list [DIR]`** prints the platforms below DIR, `name version directory`, and
  fails for an invalid or duplicate name.
- **`kplan platform affected [FILE...]`** prints the platforms a change of the files changes (a
  layer's `kplan.yaml`, or a file their build takes; files from standard input if none are given),
  e.g. `git diff --name-only main... | kplan platform affected`: which platforms a pull request
  must check, and give a new version.
- **Path sources** (`run`, `describe`, test instances, `--platform`, `KPLAN_LOCAL`) naming a
  platform with bases are merged the same way into the workspace; the bases must be in the
  repository. `KPLAN_LOCAL=auto:` finds a platform by its name (`…/platforms/<name>`) and by its
  module's.
- **Applications** import the settings as `import platform` (`platform.settings`): KCL reads every
  `.k` file of the settings directory as one package, whatever the files are named.

### Describe

`describe` shows a service owner what a package needs and what an instance can configure, e.g.
before writing its `main.k`:

```sh
kplan describe apps/broker                                      # the package of an application
kplan describe data-services/messaging/mosquitto                # a package directory, with or without a platform
kplan describe <registry>/packages/messaging/mosquitto:2.0.22   # a package, for the platform here
```

The modules are fetched as by `run` (the lock if current, `--package`, `--packages` and
`--platform` replace them); nothing is written into the checkout. A package reference
`URL:VERSION` (an OCI repository) is described with the platform of the application spec in the
current directory or above, or with `--platform DIR`. So is a package directory (or its
`kplan.yaml`), but it needs no platform: without one, its metadata is evaluated with the newest
schema release compatible with the version the package is written for (from `KPLAN_SCHEMA_OCI`)
and a stand-in engine, which only declares the names packages use. The toolchain and whether the
platform provides the handlers are then left out. A package that imports `crs` (custom resource
handlers) needs a platform for its metadata; without one, or without registry access, the
description is limited to what needs no evaluation, with a note. The output (`-o yaml`: as
YAML):

- the package: name, category, version, source, digest, schema version;
- what the package declares at the top level of its module, `metadata = schema.Metadata {...}`:
  owner, contact, description, development status, intended stage, tags; the images it deploys
  (`images`), each with the release notes of its version (`{version}` and `{tag}` filled in: the
  version in the tag, `v2.0.22-alpine` is 2.0.22, and the tag); its storage requirements
  (`persistence`), which the instance binds; the custom resource handlers it was developed with,
  each with whether the platform has it. A package without top-level metadata gets a note;
- its configuration: the public schemas of its files with the comments above them, the one
  extending `schema.InstanceConfig` first.

### Package tests

`package-test PATH` runs the tests of a package, its `*_test.k` files, with `kcl test`: `PATH` is
a test instance of the package, whose modules (engine, schema, platform, crs) the tests compile
against, prepared as by `run`. Nothing is written into the checkout. A package without tests is reported; failing tests make the command fail.

### Cache

The cache (`KPLAN_CACHEDIR`) removes what no command has used for a while; anything removed is
downloaded again when it is used:

| Entry | Path | Removed after unused for |
|---|---|---|
| Lock workspace: platform, engine, schema, dependencies and handlers of a lock, shared by all applications on them | `<cache>/<lock hash>/`, with its package roots | `KPLAN_CACHE_MAX_UNUSED_DAYS` (default 7) |
| Package root: one version of a package in a lock workspace | `<cache>/<lock hash>/packages/[<category>/]<name>/<digest>/` | `KPLAN_CACHE_MAX_UNUSED_DAYS` |
| Application state: the modules last resolved by `run`, its workspace, `package-test`'s test root, `describe`'s state | `<cache>/run/<hash>/`, `<cache>/describe/<hash>/` | `KPLAN_STATE_MAX_UNUSED_DAYS` (default 30) |
| Leftovers of interrupted commands | `<cache>/.staging-*`, `<cache>/.trash-*`, `.package-*` | a day |

`0` keeps the entries of that kind. Only directories kplan created are removed, also in a
shared `KPLAN_CACHEDIR` such as `/tmp`. Commands clean the cache when they finish, at most once a
day; a failed cleanup is only a warning.

`kplan cache clean` cleans at once, with the limits above, `--days N` for all entries, or
`--all` for everything; `--dry-run` (`-n`) lists what would go. It prints each entry with its last
use and size, and the total.

Removing the state of `run` removes the workspace its `kcl.mod` points to: `kcl run` and the
language server fail on the application until the next `kplan run`.

In Argo CD, a render calls the plugin again only when its manifest cache expires (the repo
server's `--repo-cache-expiration`, default 24 h) or on a new commit, so its lock workspaces are
used at least that often: keep `KPLAN_CACHE_MAX_UNUSED_DAYS` above it. The
[argocd-cmp](https://github.com/kplan-k8s/argocd-cmp) image sets it to 2.

### Versions

Modules name the versions of the modules they are built against. `versions` keeps these
references in sync:

| Reference | In | Key |
|---|---|---|
| schema | engine, handler, packages and platform manifests | `spec.schema.version`, `spec.toolchains[].schema.version` |
| engine | platform manifests | `spec.engine`, `spec.toolchains[].engine` |
| handlers | platform manifests | `spec.handlers.<name>`, `spec.toolchains[].handlers.<name>` |
| platform | application specs | `spec.platform` |
| package | application specs | `spec.package` |

`versions list` prints the versions published in a registry, newest first (`--latest`: only the
newest), of one package or platform directory, or of any OCI repository:

```sh
kplan versions list ghcr.io/kplan-k8s/platforms/reference    # a repository's URL
kplan versions list reference --oci ghcr.io/kplan-k8s         # a platform: <oci>/platforms/<name>
kplan versions list user-apps/media/navidrome                 # a package: $CUSTOM_OCI/packages/<category>/<name>
```

Tags that are no release version (`latest`, `1.2.0-rc.1`) are left out. Registries list the
versions of a repository, not which repositories there are, so the artifact is always named.

`versions check` reports
- if a module has unpublished changes (pending push, tags not current).
- if a module does not refer to the latest available version

It fails if a reference is outdated. The schema version of packages, handlers and toolchains is
a minimum (see [Platforms and toolchains](#platforms-and-toolchains)): an older one is never
outdated, and `versions update` leaves it; its author raises it when the module needs something
newer.

The current version is defined as
- `version` of a checked out module's manifest
- else, unless `--offline`, the latest release published at its URL
  - the highest OCI or git tag made of numbers and dots, optionally prefixed with `v`
  - for OCI sources, also the latest release in `CUSTOM_OCI` (`--oci`), if newer.

The output is a table with a row per **component** that is not ok: not released, or with a
reference that is not current; a last line counts the components that are ok. `-v` lists every
component: every application spec, every package, platform, handler and engine manifest, and the
schema, in this order (`--rev`: the reverse). `--provenance` prints to stderr where each version
comes from (the checked out manifest, or the latest tag of a URL).
Below a package, only its own `kplan.yaml` counts; its test instances are left out. The
columns are the component, its version (none for application specs), whether it is released,
and its references that are not current, as `<module> <referenced> / <current>`, in the order
of `versions update` (`<referenced> -> <current>`); they line up (with `-v`):

```text
apps                                                    ok
apps/vendor-x                                           packages 0.2.0 / 0.3.0
packages       0.3.0  not released: version not tagged  engine 0.1.0 / 0.1.1    schema 0.1.0 / 0.1.1
platform       0.2.0  released                          ok
engine         0.1.1  released                          schema 0.1.0 / 0.1.1
schema         0.1.1  released                          ok
```

`versions update [NAME]` 
- sets the references of the components (default: all) to the current versions
- lists the components whose references change (`-v`: all), indicating the changed ones
- `--dry-run` prints the changes without making them.
- References whose current version cannot be found stay, and make the command fail.

Releases ripple through: a new engine version makes the references in the platforms outdated;
updating them changes the platforms, which then need a new version, which makes the references
in the application specs outdated, and so on. Run `versions check` and `versions update` until
everything is current and released.

In the kplan wrapper, `make versions [C=COMPONENT...]` and `make versions-update
[C=COMPONENT...]` run them over all checkouts.

### Custom resource handlers

Custom resource handlers are KCL modules that render custom resources for the engine and give
packages schemas for them.

Handlers are KCL modules, listed in platform's `kplan.yaml` (`spec.handlers`, see below).
`resolve` locks them like the other modules and generates two files from them.

- `platform/handlers.k`: one import and one entry per handler; the platform settings call its
  `customResources` function;
- the module `crs`: one alias per handler schema (`type ServiceMonitor = monitoring.ServiceMonitor`), so packages contain `crs.ServiceMonitor {...}` without importing the handler.

`render` writes them into every new workspace (replacing a `handlers.k` shipped with the
platform, with a warning if it differed), next to one directory per handler. `crs` exists also
without handlers, as the packages depend on it. If kcl fails because a package uses a schema
the handlers do not provide, the error gets a hint.

`prepare` writes them into a checkout, for platform and handler developers: with `--crs DIR`,
`crs/` with a `kcl.mod` pointing to the handlers in the workspace render uses for the lock.
Package authors need neither: `run` generates them in its workspace.

With `--platform DIR` the platform's `handlers.k` is created. It does not edit the platform's `kcl.mod`, but warns about handlers missing from its dependencies.

`prepare --check` writes and fetches nothing and fails if a file is missing or was generated from another lock
(`crs/` only if the platform has handlers).

Generated files are not meant to be committed.

## Install

Download the binary for your platform from the [releases](https://github.com/kplan-k8s/cli/releases),
verify it and put it on `PATH`:

```sh
sha256sum -c SHA256SUMS --ignore-missing
install -m 0755 kplan_<version>_linux_amd64 /usr/local/bin/kplan
```

Or build it (Go 1.26 or newer): `make build` (writes `bin/kplan`), `make install` (builds
and installs it to `/usr/local/bin`; `make install PREFIX=~/.local` to `~/.local/bin`, without
root), or `go install github.com/kplan-k8s/cli/cmd/kplan@latest`.

Shell completions are in the release (`completions/`) or generated with
`kplan completion bash|zsh|fish|powershell`.

**Runtime requirements:** (on `PATH`)
- `git` (for git sources)
- `kcl` (for `render`)

## Supported platforms

| Platform | Status |
|---|---|
| Linux amd64 | built, unit-tested (including the built binary, against local git repositories and a fake `kcl`) |

## Available but unsupported platforms

| Platform | Status |
|---|---|
| macOS amd64, arm64, Linux arm64, Windows amd64, arm64 | not in the releases; `make release` builds them (cross-compiled), untested |

## Configuration reference

### Application spec (`kplan.yaml`)

```yaml
apiVersion: kplan.io/v1alpha1
kind: KPlan
spec:
  enforceLocks: true    # optional, default true; see below
  package: { type: oci, url: oci.example.com/packages/messaging/mosquitto, version: 2.1.2 }   # oci | git | path
  platform: { type: oci, url: oci.example.com/kplan/platform, version: 0.0.9 }
```

Versions are taken exactly as written: `1.30` means the tag `1.30`, never the number 1.3. An
application spec has no version of its own: a top-level `version` is an error.

During `render`, the applicable spec file is searched from the application directory upwards:
the nearest one applies.

**Renovate.** Written as above, on one line with `type`, `url` and `version` in this order, oci
package and platform references are found by a Renovate regex manager (`docker` datasource):

```json
{
  "customType": "regex",
  "managerFilePatterns": ["/(^|/)kplan\\.yaml$/"],
  "matchStrings": ["(package|platform):\\s*\\{\\s*type:\\s*oci,\\s*url:\\s*(?<depName>[^,\\s]+),\\s*version:\\s*(?<currentValue>[^,\\s}]+)"],
  "datasourceTemplate": "docker",
  "versioningTemplate": "loose"
}
```

`resolve` warns about oci references of the spec that this rule does not find.

**Overlays and bases.** A spec below another one only needs what differs. Usually, a spec at
the top names the platform, and each application has its own spec with its package, its own
lock file and its instance next to it:

```yaml
# apps/kplan.yaml: a base for the specs below
apiVersion: kplan.io/v1alpha1
kind: KPlan
spec:
  platform: { type: oci, url: oci.example.com/platform, version: 2.1.0 }

# apps/broker/kplan.yaml (instance: apps/broker/main.k, import packages.mosquitto)
apiVersion: kplan.io/v1alpha1
kind: KPlan
spec:
  package: { type: oci, url: oci.example.com/packages/messaging/mosquitto, version: 2.1.2 }
```

A spec without a package, and none above it, is a **base**: it is not resolved on its own
(`resolve DIR` skips it, `resolve SPEC` fails with `missing spec for package`).

Every setting a spec leaves out (`enforceLocks`, `package`, `platform`) comes from the
nearest spec above that has it, up to the top of the repository (`resolve`, `prepare`) or `TOP`
(`render`; in GitOps, the repository's top too). A `kplan.yaml` of another kind ends the search,
e.g. the manifest of the module whose test instances a spec is for. An inherited `path` source
stays where it points to: the lock records it relative to the overlay.

Every spec has its own lock file, with what it resolved to. When a spec above changes, the
overlays' locks get stale: `render` refuses them (`... is not resolved for ... as it is now`)
until they are resolved again. `kplan resolve apps` resolves every spec in `apps/` and below.

**Test instances in a module repository.** A package or platform repository may have an `apps/`
directory with an application spec and instances for its own tests, like the examples of the
engine. The spec takes the module under development from the checkout with a `path` source and
everything else from the registries, as a GitOps render would:

```yaml
# packages repository: apps/kplan.yaml
spec:
  package: { type: path, url: .. }
  platform: { type: oci, url: oci.example.com/kplan/platform, version: 0.0.9 }

# platform repository: apps/kplan.yaml
spec:
  package: { type: oci, url: ghcr.io/kplan-k8s/packages, version: 0.0.86 }
  platform: { type: path, url: .. }
```

`kplan run apps/<instance>` renders an instance, without a lock file. The test instances
are what a service owner's application repository is: kplan writes nothing outside `apps/`,
in particular no `kcl.mod` into the package's directory. `resolve` works on them too, e.g. to
try the lock workflow. The module's `make build` does not publish `apps/`.

### Module manifests

Each module has a `kplan.yaml` at its root, specifying its dependencies:

| Module | `kind` | Content |
|---|---|---|
| package | `KPlanPackage` | `version`, `spec.schema.version`; `name` (optional: the module name in the generated `kcl.mod`, letters, digits and `_`); `category` (optional: the repository path before the name, `<registry>/<category>/<name>`, one or more elements of lowercase letters and digits, separated by `.`, `_` or `-`; `versions` matches references by it and finds release tags `<category>/<name>/<version>`) |
| platform | `KPlanPlatform` | `version`, `spec.schema` (the schema module: `version`, and `type`/`url` or `source: oci\|git\|path`), `spec.engine` (`type`, `url`, `version`) |
| engine | `KPlanEngine` | `version`, `spec.schema.version`, `spec.handlerAPIs` (handler API versions the engine supports; none: no handlers), `spec.dependencies.<name>` (`version`; `type` `oci` (default), `git`; `url`, defaults to `ghcr.io/kcl-lang/<name>`) |
| handler | `KPlanHandler` | `version`, `spec.schema.version`, `spec.handlerAPI` (the handler API it is built against), `spec.schemas` (schemas for packages, aliased in `crs`), `spec.dependencies` (as the engine's) |

The platform additionally lists its handlers in `spec.handlers.<name>` (`type` `oci` (default),
`git` or `path`; `url` required; `version`).

The schema version of the schema module must equal the one the package, the engine and every
handler declare. `resolve` also fails if the engine does not support a handler's `handlerAPI`,
if two handlers provide a schema of the same name, or if a handler's dependency conflicts with
the engine's or another handler's (same name, other source; equal ones are fetched once).

Module names are KCL identifiers (letters, digits and `_`, not starting with a digit), as they
are imported by name; handler names must also not be KCL keywords. `packages`, `platform`,
`engine`, `schema`, `app` and `crs` are reserved, and a handler must not be named like an engine
dependency.

### Types & URLs

| `type` | `url` | Digest in the lock |
|---|---|---|
| `oci` | `registry/repository` without tag; the version is the tag | manifest digest |
| `git` | `https://`, `http://`, `ssh://`, `git://`, `file://` or `user@host:path` without tag; version is used for checkout | commit hash |
| `path` | a directory, relative to the `kplan.yaml` naming it: in the spec's repository (e.g. `..` from `apps/kplan.yaml`), or inside a module fetched earlier (e.g. `../packages/engine` from the platform's manifest) | none: the directory is pinned by the commit of the spec, or by the digest of the module it lies in |

OCI artifacts:
- modules in the format of `kcl mod push` (one `<name>_<version>.tgz` layer).

Modules are fetched in the order packages, platform, engine, schema, dependencies, handlers
(each followed by its dependencies);
a `path` source must point into a module fetched before it 
(with a lock, oci and git modules are fetched first). A `path` source must stay inside the spec's
repository (`TOP` for `render`) or the module it points into; it has no `version`, and
`versions` ignores it.

### Lock file

YAML, kind `KPlanLock`: one entry per module under `spec` with `role`, `type`, `url`, `version`
and `digest` (none for `path` sources, see above), and `requested` for a module `resolve` took
from `CUSTOM_OCI` (the URL its spec or manifest names; `url` is where it came from). Written by `resolve`, read by `render` and
`prepare`, which pull oci modules by their digest (a tag moved since does not matter) and refuse
git modules whose commit differs. `role` is `core` (schema, packages, platform, engine), `dependency` or
`handler`.

### Environment

| Variable | Effect |
|---|---|
| `KPLAN_REQUIRE_LOCK` | `true` makes `render` fail if the spec sets `enforceLocks: false`. Set it in production plugins. |
| `KPLAN_TIMEOUT` | Time limit for a run, e.g. `90s` or `15m`; `0` disables it. Default `5m`. |
| `DOCKER_CONFIG` | Registry credentials: `$DOCKER_CONFIG/config.json`, else `~/.docker/config.json` (including `credHelpers`/`credsStore`). If a credential helper fails, kplan continues without credentials; a registry that refuses access then reports the helper's error too. |
| `TMPDIR` | Where temporary workspaces are created (`kplan-*`, or `kplan-debug` with `--debug`). Default `/tmp` |
| `KPLAN_CACHEDIR` | Cache directory. Default `$XDG_CACHE_HOME/kplan`, else `~/.cache/kplan` (macOS: `~/Library/Caches/kplan`; without a home directory: `$TMPDIR/kplan-cache`). Unused entries are removed, see [Cache](#cache). |
| `KPLAN_CACHE_MAX_UNUSED_DAYS` | Days after which unused lock workspaces and package versions are removed from the cache; `0` keeps them. Default `7` (the cmp image: `2`). |
| `KPLAN_STATE_MAX_UNUSED_DAYS` | Days after which the unused state of `run`, `describe` and `package-test` is removed from the cache; `0` keeps it. Default `30`. |
| `KPLAN_LOCAL` | `run`, `describe`, `package-test`: local checkouts replacing published modules, `<tag>:<path>[,...]`, e.g. `auto:~/projects/kplan` (see [Usage](#usage)). `resolve`, `render` and `versions` ignore it with a warning. |
| `KPLAN_LOCAL_PACKAGES` | `run`, `describe`, `package-test`: default of `--packages`, a package library replacing published packages; wins over `KPLAN_LOCAL`. |
| `NO_COLOR` | Set (to anything): no colors. On a terminal, kplan colors `Error:`, `warning:` and `note:` on stderr, the tables of `versions` and the text of `describe`; output to a file or pipe (e.g. Argo CD's plugin) is never colored. |
| `HTTPS_PROXY`, `NO_PROXY`, `SSL_CERT_FILE` | Standard proxy and CA settings for registry access. |
| `KPLAN_SCHEMA_OCI`, `KPLAN_SCHEMA_GIT` | The schema's URL when a platform gives only its version (`source: oci` or `git`), e.g. a mirror. Default: built in, see below. |
| `KPLAN_KCL_OCI` | The OCI base of KCL modules that engine and handler dependencies give only by version (`<base>/<name>`). Default: built in. |

The built-in defaults are `ghcr.io/kplan-k8s/schema`, `https://github.com/kplan-k8s/schema` and
`ghcr.io/kcl-lang`. `make build` replaces the last two with the kplan wrapper's settings
(`KPLAN_GIT`/schema, `KPLAN_KCL_OCI`), so a local build uses your organisation's git server and
KCL mirror without configuration; release builds always have the public defaults.

Git authentication works as with plain `git` (SSH config and keys, credential helpers).

With `CUSTOM_OCI` (or `--oci BASE`), `resolve` takes each oci module from `CUSTOM_OCI` if it has the
version there, else from its URL, and prints `note: engine 0.1.1 from ... (CUSTOM_OCI)` for each, as
`run` does (not with `--quiet`, nor with `--show` or `-v`, whose list marks them). It looks for the
path of the URL below `CUSTOM_OCI`, the longest first: for
`ghcr.io/kplan-k8s/packages/messaging/mosquitto` at `$CUSTOM_OCI/kplan-k8s/packages/messaging/mosquitto`,
`$CUSTOM_OCI/packages/messaging/mosquitto` (where a package library's `make push` puts it),
`$CUSTOM_OCI/messaging/mosquitto`, then `$CUSTOM_OCI/mosquitto`; for `ghcr.io/kplan-k8s/engine`
at `$CUSTOM_OCI/kplan-k8s/engine`, then `$CUSTOM_OCI/engine`. This
tests builds pushed to a test registry before their release, or uses a mirror. The lock records
where each module came from; `render` fetches from there and does not read `CUSTOM_OCI`, so a lock
for a GitOps repository must be resolved with a registry the GitOps tool can reach (or without
`CUSTOM_OCI`). If none has the version, the error names them all.

`enforceLocks: false` makes `render` resolve the modules from the spec instead of reading the lock
(convenient for development, no guaranteed reproducibility).

### In CI, e.g. Gitea Actions

The [argocd-cmp](https://github.com/kplan-k8s/argocd-cmp#in-ci) image has `kplan`, `kcl`, `git` and `make`,
runs as a user without root and keeps the cache in `/tmp` (`KPLAN_CACHEDIR`): a job runs in it as
its container, also on a Gitea runner on Kubernetes. The workflows of [the application specs
repository](https://github.com/kplan-k8s/engine/blob/main/docs/guides/application-repository.md)
and the [package library template](https://github.com/kplan-k8s/package-template/blob/main/docs/setup.md) do so.

- **Registry credentials:** no `docker login` needed: write a `config.json` with an `auths` entry
  for the registry from the job's secrets into a writable directory and point `DOCKER_CONFIG`
  at it.
- **Mirrors:** `KPLAN_SCHEMA_OCI` and `KPLAN_KCL_OCI` where `resolve` runs. The lock records the
  URLs, so `render` (Argo CD) needs only read access to them, no mirror settings.
- **Git sources** on a private server: credentials as for plain `git`, e.g. a credential helper
  or `url.<base>.insteadOf` with a token in the job's git configuration; not in the URL of
  `kplan.yaml`, which the lock file records as written.
- **No cache between runs** on ephemeral runners: resolve only the directories whose
  `kplan.yaml` changed; `resolve DIR` downloads each module once for all specs below `DIR`.

## Argo CD

`render` is what Argo CD's config management plugin runs: [argocd-cmp](https://github.com/kplan-k8s/argocd-cmp)
has the image and the installation.

## Development

```sh
make all          # gofmt check, go vet, unit tests, build bin/kplan (with the wrapper's default sources, if any)
make check        # everything CI runs: all, race detector, staticcheck, govulncheck
make release      # dist/: binaries for all targets (TARGETS="linux/amd64 ..." for fewer), shell completions, SHA256SUMS
make fmt          # format the code
```

Layout:
- `cmd/kplan` (entry point)
- `internal/cli` (command line)
- `internal/kplan` (resolve, render)
- `internal/spec` and `internal/lock` (file formats)
- `internal/source` (oci, git, path)
- `internal/kclmod`
- `internal/runner` (subprocesses)
- `internal/fsutil`
- `internal/workspace`
- `internal/diag`
- `internal/versions` (versions check and update)
- `internal/constants` (default schema and KCL module sources, set at build time or overridden by the environment)
- `internal/ocitest` is a test registry.

**CI** is defined in `.github/workflows/ci.yml.disabled` (disabled; rename it to `ci.yml` to enable).

**Release:** push a tag `vX.Y.Z`; CI tests, builds all targets and publishes a GitHub release with
the binaries, completions and `SHA256SUMS`. The version is injected from `git describe`.

### Limits and safety

- Credentials embedded in http(s) URLs are masked in all output; `resolve` warns about cleartext credentials in `kplan.yaml`, because the lock file stores URLs as written and is committed.
- At most 100 MiB per OCI artifact and per extracted archive, 100,000 archive entries. These limits are fixed.
- On SIGINT/SIGTERM or time-out, the running tool (and, without a terminal, everything it started)
  is stopped and the workspace removed; a second signal exits at once.
- Archives cannot write outside the module directory; module names, git URLs, OCI references and `path` sources are validated.

## License

Apache-2.0, see [LICENSE](LICENSE). Copyright The KPlan authors.
