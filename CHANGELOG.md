# Changelog

Decisions about kplan-cli, with their reasons; newest first. Versions are the release tags.

## 2026-12-21

- 0.13.3: `kplan describe PACKAGE_DIR` describes a package directory: with the platform of `--platform`
  or of the application spec here or above, or without a platform. A package's storage
  requirements, images and handlers are its own, but they are KCL code, evaluated by kcl, which
  needs the modules the package imports: without a platform, the newest schema compatible with the
  version the package is written for (as a toolchain would choose it) and a stand-in engine with
  the names packages use, never called. `crs` cannot be stood in (its content is the platform's
  handlers): such packages, and evaluation failures (no registry), get what needs no evaluation
  and a note.

## 2026-12-20

- 0.13.2: a new entry of the cache of locked modules is completed in a staging directory and
  installed with one rename, as the other cache entries already were: it was created in place
  and filled afterwards, so that concurrent renders on an empty cache (an Argo CD refresh after
  the plugin's sidecar restarted) used it half-filled ("file not found: …/platform/kplan.yaml"),
  and an entry whose filling failed stayed broken.

- 0.13.1: kcl runs with a package cache of its own (`KCL_PKG_PATH`, a temporary directory per run):
  with a shared one, concurrent renders (an Argo CD refresh of many applications) waited for its
  lock, and kcl printed "waiting for package-cache lock..." to stdout, before the manifests, which
  Argo CD then failed to parse. kplan gives kcl every module as a path dependency, so kcl needs
  nothing from a shared cache.

## 2026-12-16

- CI tests on Linux only and releases carry the Linux amd64 binary only: the macOS runner, and
  the arm, macOS and Windows builds, made CI take too long, and no binary but Linux amd64 is
  tested. `make release` still builds every target; `TARGETS` narrows it, as CI does.

- `kplan versions list DIR|URL` prints the versions published of a package or platform directory
  (below `--oci`/`CUSTOM_OCI`, as `packages/<category>/<name>` and `platforms/<name>`) or of an OCI
  repository. One artifact per call: registries list a repository's tags, but most have no
  portable way to list the repositories below a base (ghcr.io has no catalog).

- Platforms from layered directories (engine `docs/concepts/platform-layers.md`): `kplan platform
  build` merges a platform with the bases above it into one directory, `kplan platform list`
  lists a repository's platforms and checks their names, `kplan platform affected` lists those a
  change touches, through their bases too (for the Makefile's `changed` and `check-changed`). Merging happens when a platform is
  built, not when an application is rendered: a published platform is flat, as before, so every
  kplan and plugin version renders it, and the application spec and lock file are unchanged. Path
  sources merge too, so that test instances and `KPLAN_LOCAL` render what will be published.
  `toolchains` is replaced as a whole: merging list elements would need a key, and neither the
  position nor the engine version stays stable across an engine upgrade.

## 2026-12-13

- 0.12.2: a package's `category` may have several path elements (`user-apps/media`), e.g. to
  mirror a library's directories in its registry paths, as Debian's and Gentoo's categories do. `--packages` and `versions` match a category
  against the end of the repository path before the name.
- 0.12.1: macOS (CI tests there too): paths in the generated `kcl.mod` files are relative to the
  physical directories. Below a symbolic link (macOS's temporary directory is below `/var`, a link
  to `/private/var`), a path relative to the link's name climbs from its target and misses.
  `XDG_CACHE_HOME` is honoured on every system, as documented; Go's default for macOS ignores it.
- 0.12.1: CI builds and checks with the latest Go release instead of the minimum in `go.mod`: the
  minimum (1.26.0) lacks the standard library's security fixes, which govulncheck reports, and
  the release binaries would ship without them.
- CI is active again; a version tag (as all KPlan tags, without `v`) publishes a GitHub release
  with the binaries, completions and `SHA256SUMS`, so that kplan can be installed without Go.
- 0.12.0: kplan-cli is renamed to `kplan` (binary, command, completions, release assets, the
  header of generated files). `-ctl` would suggest a client of a running system; KPlan is an
  offline build-and-render tool like helm, and the short name fits it. Renamed before the public
  release, as the name is in the Argo CD plugin, every generated file and every Makefile. The
  repository stays `kplan-k8s/cli`. Files written by older versions are still recognised.
- Licence: Apache-2.0, copyright "The KPlan authors". The licence of what KPlan builds on
  (Kubernetes, Argo CD, KCL), permissive so that organisations can build private engines,
  packages and platforms on it, with a patent grant. The templates are MIT-0, the package library
  MPL-2.0.

## 2026-12-12

- 0.11.0: platforms with several **toolchains** (`apiVersion: kplan.io/v1alpha2`), chosen by
  `resolve` for the package's schema version and recorded in the lock (`toolchain` of the
  platform entry). Before, package, engine, settings and handlers had to name the same schema
  version, so a new schema moved every package and platform at once; now a package can stay on
  an older schema or move alone (design: engine repository,
  `docs/concepts/schema-compatibility.md`). The schema declares how far back it is compatible
  (`schema/kplan.yaml`), as only its author knows when something broke; the platform declares
  no range. The newest fitting engine wins, so that the result depends only on the locked
  platform and package versions. The list has no names: the platform's digest makes an index
  stable. Shared settings modules are path dependencies inside the platform only, so the
  platform's digest covers them and nothing extra is fetched or locked. `v1alpha1` platforms
  remain one toolchain.
- 0.11.0: `versions` treats the schema version of packages, handlers and toolchains as a
  minimum: never outdated, not updated. Raising it is the author's decision.

## 2026-12-11

- The design notes of the handler support (`docs/HANDLERS.md`) are removed; the README documents
  the behaviour, and the decisions are recorded here.

## 2026-11-13

- 0.10.14: `describe` lists the images of a package (`metadata.images`) with their release notes,
  `{version}` and `{tag}` filled in. The placeholders are resolved here, because KCL can't
  rewrite a config value from the schema.
- 0.10.13: the cache removes entries unused for `KPLAN_CACHE_MAX_UNUSED_DAYS` (lock workspaces,
  package versions; default 7) and `KPLAN_STATE_MAX_UNUSED_DAYS` (state of `run`, `describe`,
  `package-test`; default 30). A package version is removed on its own, so Renovate's package
  updates do not cost the platform. Use is recorded in a file per entry, as file systems often
  don't keep access times.

## 2026-11-01

- 0.10.7: `KPLAN_LOCAL` replaces published modules with local checkouts in `run`, `describe` and
  `package-test`. `resolve`, `render` and `versions` ignore it: a lock pins published modules,
  and CI and Argo CD never depend on a developer's checkouts.

## 2026-10-31

- 0.10.4, 0.10.5: `describe` shows a package's metadata and configuration schema, for service
  owners before they configure an instance; `package-test` runs a package's tests against a test
  instance's modules.

## 2026-10-30

- 0.10.0: packages are cached per version in a workspace cached without the package, so all
  applications on the same platform, engine and schema share one; `resolve DIR` downloads each
  module once for all specs.

## 2026-10-29

- 0.9.2, 0.9.3: `run PATH` renders from the spec, the lock optional, for developers; `render`
  stays strict, for Argo CD. `run` writes a lasting `kcl.mod`, so that `kcl run` and the language
  server work afterwards. A local package is used in place, through a symbolic link, so edits show
  up at once and a `kcl.mod` above it (a library's) does not become its root. Packages have no
  `kcl.mod`; test instances of a package library need no lock file. The cache moved to
  `$XDG_CACHE_HOME/kplan`.

## 2026-10-28

- 0.9.0: `push` publishes a KCL module in the format of `kcl mod push`, with kplan-cli's
  credentials: `kcl mod push` failed where the desktop keyring is not reachable (ssh).
- An optional package category is part of the repository path; `versions` matches references by
  category and name.

## 2026-10-27

- 0.8.0, package versions:
  - one OCI artifact per package and version, not per library, so that an update of one
    application does not bring the changes of all others;
  - one application spec per application directory; the platform comes from a spec above;
  - a package version is one application version, following the image tag; instances can't
    override the tag;
  - Renovate proposes new package versions to service owners and new image tags to package
    authors; the lock file is updated in the pull request, before the merge, so that `main` is
    never stale for Argo CD;
  - authors publish by a release tag or the label `release`, never by a merge alone;
  - the platform stays locked by digest; instance names stay with the GitOps tool;
  - the application spec has no top-level `version`.
- Without a working credential helper, kplan-cli continues without credentials.

## 2026-10-25

- `CUSTOM_OCI` (`--oci`) is searched first for oci modules, so a company or test registry can
  serve modules whose specs name the official one.

## 2026-10-24

- `versions check` and `update` keep the version references between modules in sync.

## 2026-10-23

- Custom resource handlers:
  - schema name conflicts between handlers are errors; aliasing can be added later without
    breaking anything;
  - `resolve` (or `prepare`, for an existing lock) writes the generated `crs` module and
    `handlers.k` into a checkout, where a package or platform developer needs them;
  - `resolve` checks the handler API version a handler is built against with those the engine
    supports.
- First public release (0.7.0).
