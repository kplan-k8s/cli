package constants

import "os"

// Default module sources: the schema when a platform names only its version, and the KCL
// modules engine and handler dependencies name only by version.
//
// They are variables so that a build can set them, as `make build` does from the kplan
// wrapper's settings:
//
//	-ldflags "-X github.com/kplan-k8s/cli/internal/constants.DefaultSchemaOCI=registry.example.com/kplan/schema"
//
// At run time the environment variables below override them; use SchemaOCI, SchemaGit and
// KCLOCI to read the values in effect.
var (
	DefaultSchemaOCI = "ghcr.io/kplan-k8s/schema"
	DefaultSchemaGit = "https://github.com/kplan-k8s/schema"
	DefaultKCLOCI    = "ghcr.io/kcl-lang"
)

// Environment variables overriding the default module sources.
const (
	SchemaOCIEnv = "KPLAN_SCHEMA_OCI"
	SchemaGitEnv = "KPLAN_SCHEMA_GIT"
	KCLOCIEnv    = "KPLAN_KCL_OCI"
)

// SchemaOCI returns the OCI repository of the schema: $KPLAN_SCHEMA_OCI, else DefaultSchemaOCI.
func SchemaOCI() string { return fromEnv(SchemaOCIEnv, DefaultSchemaOCI) }

// SchemaGit returns the git repository of the schema: $KPLAN_SCHEMA_GIT, else DefaultSchemaGit.
func SchemaGit() string { return fromEnv(SchemaGitEnv, DefaultSchemaGit) }

// KCLOCI returns the OCI base of the KCL modules: $KPLAN_KCL_OCI, else DefaultKCLOCI.
func KCLOCI() string { return fromEnv(KCLOCIEnv, DefaultKCLOCI) }

func fromEnv(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}
