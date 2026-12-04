package main

import (
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestCheckPRBody runs hack/check-pr-body.sh on PR bodies and checks that it
// accepts the valid ones and names every problem in the invalid ones.
func TestCheckPRBody(t *testing.T) {
	skipWithoutScriptTools(t)

	note := func(text string) string { return "```release-note\n" + text + "\n```\n" }
	// desc is a filled-in Description section, so cases about other fields pass it.
	desc := "# Description\n\nExplains the change.\n\n# Change Type\n"
	cases := []struct {
		name string
		body string
		// wantErrs lists a fragment of each error the script must print, in
		// order. Empty means the body is valid.
		wantErrs []string
	}{
		{name: "fix with note", body: desc + "/kind fix\n" + note("Fixed a crash.")},
		{name: "NONE in any case", body: desc + "/kind cleanup\n" + note("none")},
		{name: "deprecated alias", body: desc + "/kind bug_fix\n" + note("Fixed it.")},
		{name: "upper case and Windows line endings", body: "# Description\r\nExplains it.\r\n# Change Type\r\n/KIND Feature\r\n```release-note\r\nAdded it.\r\n```\r\n"},
		{name: "test kind with NONE", body: desc + "/kind test\n" + note("NONE")},
		{name: "test kind beside a changelog kind", body: desc + "/kind test\n/kind fix\n" + note("Fixed a test-visible bug.")},
		{
			name:     "PR template untouched",
			body:     "# Description\n<!--\nA concise explanation.\n-->\n# Change Type\n<!--\n/kind fix\n```release-note\nExample.\n```\n-->\n",
			wantErrs: []string{"Description\" section is empty", "No /kind line found", "No release-note block found"},
		},
		{name: "empty body", body: "", wantErrs: []string{"No \"# Description\" section", "No /kind line found", "No release-note block found"}},
		{name: "unsupported kind", body: desc + "/kind fix\n/kind bogus\n" + note("Fixed it."), wantErrs: []string{`Unsupported "/kind bogus"`}},
		{name: "empty release note", body: desc + "/kind fix\n```release-note\n\n```\n", wantErrs: []string{"release-note block is empty"}},
		{name: "note on a test-only PR", body: desc + "/kind test\n/kind flake\n" + note("Tests are faster."), wantErrs: []string{"release note would be dropped"}},
		{name: "note on a design PR", body: desc + "/kind design\n" + note("A design."), wantErrs: []string{"release note would be dropped"}},
		{name: "Description with subheadings", body: "# Description\n## Motivation\nWhy.\n# Change Type\n/kind fix\n" + note("NONE")},
		{name: "Description heading only", body: "# Description\n\n\n# Change Type\n/kind fix\n" + note("NONE"), wantErrs: []string{"Description\" section is empty"}},
		{name: "no Description heading", body: "/kind fix\n" + note("NONE"), wantErrs: []string{"No \"# Description\" section"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.Command("bash", "check-pr-body.sh")
			cmd.Env = append(os.Environ(), "PR_BODY="+tc.body, "GITHUB_ACTIONS=")
			out, err := cmd.CombinedOutput()
			if len(tc.wantErrs) == 0 {
				require.NoError(t, err, "valid body rejected:\n%s", out)
				require.Contains(t, string(out), "PR description OK")
				return
			}
			var exitErr *exec.ExitError
			require.True(t, errors.As(err, &exitErr), "invalid body accepted:\n%s", out)
			require.Equal(t, 1, exitErr.ExitCode(), "output:\n%s", out)
			require.Equal(t, len(tc.wantErrs), countLines(string(out), "ERROR: "), "output:\n%s", out)
			for _, want := range tc.wantErrs {
				require.Contains(t, string(out), want)
			}
		})
	}

	t.Run("PR_BODY unset", func(t *testing.T) {
		cmd := exec.Command("bash", "check-pr-body.sh")
		for _, kv := range os.Environ() {
			if !strings.HasPrefix(kv, "PR_BODY=") {
				cmd.Env = append(cmd.Env, kv)
			}
		}
		out, err := cmd.CombinedOutput()
		var exitErr *exec.ExitError
		require.True(t, errors.As(err, &exitErr), "output:\n%s", out)
		require.Equal(t, 2, exitErr.ExitCode(), "output:\n%s", out)
	})
}

func countLines(s, prefix string) int {
	n := 0
	for _, line := range strings.Split(s, "\n") {
		if strings.HasPrefix(line, prefix) {
			n++
		}
	}
	return n
}
