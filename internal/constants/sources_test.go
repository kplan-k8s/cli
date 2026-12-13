package constants

import "testing"

func TestSourcesFromEnvironment(t *testing.T) {
	for _, tt := range []struct {
		env string
		get func() string
		def string
	}{
		{SchemaOCIEnv, SchemaOCI, DefaultSchemaOCI},
		{SchemaGitEnv, SchemaGit, DefaultSchemaGit},
		{KCLOCIEnv, KCLOCI, DefaultKCLOCI},
	} {
		t.Setenv(tt.env, "")
		if got := tt.get(); got != tt.def {
			t.Errorf("%s empty: %q, want the default %q", tt.env, got, tt.def)
		}
		t.Setenv(tt.env, "mirror.example.com/x")
		if got := tt.get(); got != "mirror.example.com/x" {
			t.Errorf("%s set: %q", tt.env, got)
		}
	}
}
