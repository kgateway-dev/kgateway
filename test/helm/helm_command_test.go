package helm

import (
	"os"
	"os/exec"
	"strings"
	"sync"
)

// helmCommandParts resolves the helm command once per test binary. With HELM
// unset it asks `go tool -n helm` for the cached tool binary and execs that
// directly, so each of the package's ~100 renders skips the go command's
// startup and module checks.
//
// The lookup forces CGO_ENABLED=0. helm is pure Go, and the build cache keys
// tool binaries on the cgo setting: CI runs these tests with CGO_ENABLED=1 (for
// -race) but builds helm with CGO_ENABLED=0 when it packages the charts, so
// inheriting the test's setting would rebuild helm from scratch mid-run.
var helmCommandParts = sync.OnceValue(func() []string {
	if helm := strings.Fields(os.Getenv("HELM")); len(helm) > 0 {
		return helm
	}
	lookup := exec.Command("go", "tool", "-n", "helm")
	lookup.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := lookup.Output(); err == nil {
		if path := strings.TrimSpace(string(out)); path != "" {
			return []string{path}
		}
	}
	return []string{"go", "tool", "helm"}
})

func helmCommand(args ...string) *exec.Cmd {
	cmdParts := helmCommandParts()
	return exec.Command(cmdParts[0], append(cmdParts[1:], args...)...) //nolint:gosec // G204: helm binary is sourced from the HELM env var (set by the developer/test harness) or the go tool cache, not untrusted input
}
