package main

import (
	"os/exec"
	"strconv"
	"strings"
	"testing"
)

// skipWithoutScriptTools skips the test unless bash 4 or later, perl and every
// extra tool named are on PATH. The hack/lib/pr-body.sh helpers use perl and
// bash namerefs, and generate-release-notes.sh uses associative arrays; macOS
// ships bash 3.2.
func skipWithoutScriptTools(t *testing.T, extra ...string) {
	t.Helper()
	for _, tool := range append([]string{"bash", "perl"}, extra...) {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not found on PATH", tool)
		}
	}
	out, err := exec.Command("bash", "-c", "echo ${BASH_VERSINFO[0]}").Output()
	if err != nil {
		t.Skipf("cannot read the bash version: %v", err)
	}
	if major, err := strconv.Atoi(strings.TrimSpace(string(out))); err != nil || major < 4 {
		t.Skipf("bash 4 or later is required, found %q", strings.TrimSpace(string(out)))
	}
}
