package versions

import "github.com/kplan-k8s/cli/internal/spec"

// parse reads a release version (see spec.ParseVersion).
func parse(v string) ([]int, bool) { return spec.ParseVersion(v) }

// compare orders two versions numerically (see spec.CompareVersions).
func compare(a, b string) int { return spec.CompareVersions(a, b) }

// latest returns the highest release among tags, or "" if there is none.
func latest(tags []string) string {
	best := ""
	for _, t := range tags {
		if _, ok := parse(t); ok && (best == "" || compare(t, best) > 0) {
			best = t
		}
	}
	return best
}
