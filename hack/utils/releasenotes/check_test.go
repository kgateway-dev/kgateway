package main

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCheckPRBody(t *testing.T) {
	note := func(text string) string { return "```release-note\n" + text + "\n```\n" }
	// desc is a filled-in Description section, so cases about other fields pass it.
	desc := "# Description\n\nExplains the change.\n\n# Change Type\n"
	cases := []struct {
		name string
		body string
		// wantErrs lists a fragment of each problem expected, in order. Empty
		// means the body is valid.
		wantErrs []string
	}{
		{name: "fix with note", body: desc + "/kind fix\n" + note("Fixed a crash.")},
		{name: "NONE in any case", body: desc + "/kind cleanup\n" + note("none")},
		{name: "deprecated alias", body: desc + "/kind bug_fix\n" + note("Fixed it.")},
		{name: "upper case and Windows line endings", body: "# Description\r\nExplains it.\r\n# Change Type\r\n/KIND Feature\r\n```release-note\r\nAdded it.\r\n```\r\n"},
		{name: "test kind with NONE", body: desc + "/kind test\n" + note("NONE")},
		{name: "test kind beside a changelog kind", body: desc + "/kind test\n/kind fix\n" + note("Fixed a test-visible bug.")},
		{name: "bare /kind followed by prose", body: desc + "/kind\n\nfix the crash first.\n" + note("Fixed it."), wantErrs: []string{"No /kind line found"}},
		{name: "closing fence on the note's line", body: desc + "/kind fix\n```release-note\nFixed it. ```\n"},
		{name: "misspelled release-notes tag", body: desc + "/kind fix\n```release-notes\nFixed it.\n```\n", wantErrs: []string{"No release-note block found"}},
		{name: "Description with subheadings", body: "# Description\n## Motivation\nWhy.\n# Change Type\n/kind fix\n" + note("NONE")},
		{
			name:     "PR template untouched",
			body:     "# Description\n<!--\nA concise explanation.\n-->\n# Change Type\n<!--\n/kind fix\n```release-note\nExample.\n```\n-->\n",
			wantErrs: []string{`"# Description" section is empty`, "No /kind line found", "No release-note block found"},
		},
		{name: "empty body", body: "", wantErrs: []string{`No "# Description" section`, "No /kind line found", "No release-note block found"}},
		{name: "unsupported kind", body: desc + "/kind fix\n/kind bogus\n" + note("Fixed it."), wantErrs: []string{`Unsupported "/kind bogus"`}},
		{name: "empty release note", body: desc + "/kind fix\n```release-note\n\n```\n", wantErrs: []string{"release-note block is empty"}},
		{name: "note on a test-only PR", body: desc + "/kind test\n/kind flake\n" + note("Tests are faster."), wantErrs: []string{"release note would be dropped"}},
		{name: "note on a design PR", body: desc + "/kind design\n" + note("A design."), wantErrs: []string{"release note would be dropped"}},
		{name: "Description heading only", body: "# Description\n\n\n# Change Type\n/kind fix\n" + note("NONE"), wantErrs: []string{`"# Description" section is empty`}},
		{name: "no Description heading", body: "/kind fix\n" + note("NONE"), wantErrs: []string{`No "# Description" section`}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			problems := checkPRBody(tc.body)
			require.Len(t, problems, len(tc.wantErrs), "problems: %q", problems)
			for i, want := range tc.wantErrs {
				require.Contains(t, problems[i], want)
			}
		})
	}
}
