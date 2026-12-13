package constants

import (
	"time"
)

// Exported constants start with a capital letter
const (
	// DefaultKCLEdition is the KCL edition written into every kcl.mod.
	DefaultKCLEdition = "0.13.1"

	DefaultSpecFile   = "kplan.yaml"
	DefaultLockFile   = "kplan.lock.yaml"
	DefaultSchemaPath = "schema"

	// DefaultAppVersion is the version in the application's kcl.mod: an application
	// spec has none.
	DefaultAppVersion = "0.0.1"

	// DefaultTimeout bounds a run when TimeoutEnv is not set, so that a stalled
	// registry, git server or kcl cannot block a run (or an Argo CD sync) forever.
	DefaultTimeout = 5 * time.Minute

	// CacheName is the top directory for cached workspaces in the user's cache directory:
	// $XDG_CACHE_HOME/kplan, else ~/.cache/kplan (macOS: ~/Library/Caches/kplan). Overwritten by environment
	// variable KPLAN_CACHEDIR, which must hold an absolute path.
	CacheName = "kplan"
	// TempCacheName is the cache directory in the temp directory, without a home
	// directory: <temp dir>/kplan-cache.
	TempCacheName = "kplan-cache"

	// DebugName is the subdirectory for the workspace used with --debug: <temp dir>/<DebugDir>, where the temp
	// dir honours TMPDIR and defaults to /tmp.
	DebugName = "kplan-debug"
)
