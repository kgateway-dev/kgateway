package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// releaseNotesPR is one PR as the GitHub API returns it, cut down to the fields
// generate-release-notes.sh reads.
type releaseNotesPR struct {
	number int
	author string
	body   string
	labels []string
}

// TestGenerateReleaseNotes runs hack/generate-release-notes.sh against fake git
// and curl commands on PATH: git log names every PR, and curl serves each PR's
// JSON. It checks which section each release note lands in and which notes are
// left out.
func TestGenerateReleaseNotes(t *testing.T) {
	for _, tool := range []string{"bash", "jq", "perl"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not found on PATH", tool)
		}
	}
	// The script uses associative arrays, which need bash 4 or later.
	if out, err := exec.Command("bash", "-c", "echo ${BASH_VERSINFO[0]}").Output(); err != nil || atoiOrZero(strings.TrimSpace(string(out))) < 4 {
		t.Skip("bash 4 or later is required")
	}

	note := func(text string) string { return "```release-note\n" + text + "\n```\n" }
	prs := []releaseNotesPR{
		// The body's /kind lines decide; labels are only a fallback.
		{number: 1, author: "alice", body: "/kind fix\n" + note("Fix one."), labels: []string{"kind/fix"}},
		{number: 2, author: "bob", body: "/kind feature\n" + note("Body beats label."), labels: []string{"kind/fix", "release-note"}},
		{number: 3, author: "carol", body: "/kind test\n" + note("Label fills in for a test body."), labels: []string{"kind/fix"}},
		// Several kinds: the precedence order picks one, whatever the order given.
		{number: 4, author: "alice", body: note("Breaking and fix."), labels: []string{"kind/fix", "kind/breaking_change"}},
		{number: 5, author: "dave", body: "/kind test\n/kind fix\n" + note("Body fix."), labels: []string{"release-note", "size/S"}},
		// Body parsing: case, deprecated aliases, and HTML comments.
		{number: 6, author: "dave", body: "/KIND New_Feature\n" + note("Deprecated alias."), labels: nil},
		{number: 7, author: "erin", body: "<!--\n/kind feature\n-->\n/kind cleanup\n" + note("Commented kind ignored.")},
		// Design, flake and test PRs are left out, from the body or a label.
		{number: 8, author: "erin", body: "/kind design\n" + note("Design note.")},
		{number: 9, author: "frank", body: note("Flake note."), labels: []string{"kind/flake"}},
		{number: 16, author: "frank", body: "/kind test\n" + note("Test note."), labels: []string{"kind/test"}},
		// No usable kind anywhere: kept under Other Changes.
		{number: 10, author: "grace", body: note("No kind at all.")},
		{number: 11, author: "grace", body: "/kind bogus\n" + note("Unknown kind.")},
		// No note to publish.
		{number: 12, author: "heidi", body: "/kind fix\n" + note("NONE"), labels: []string{"kind/fix"}},
		{number: 13, author: "heidi", body: "/kind fix\nno block"},
		// Multi-line notes keep their lines and put the link on its own line.
		{number: 14, author: "ivan", body: "/kind bump\n" + note("Bump things:\n- a\n- b")},
		// Copilot is not listed as a contributor.
		{number: 15, author: "Copilot", body: "/kind documentation\n" + note("Docs.")},
	}

	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	prDir := filepath.Join(dir, "prs")
	require.NoError(t, os.MkdirAll(bin, 0o755))
	require.NoError(t, os.MkdirAll(prDir, 0o755))

	var log strings.Builder
	for _, pr := range prs {
		fmt.Fprintf(&log, "commit %d (#%d)\n\n", pr.number, pr.number)
		labels := make([]map[string]string, 0, len(pr.labels))
		for _, l := range pr.labels {
			labels = append(labels, map[string]string{"name": l})
		}
		data, err := json.Marshal(map[string]any{
			"user":   map[string]string{"login": pr.author},
			"title":  fmt.Sprintf("PR %d", pr.number),
			"body":   pr.body,
			"labels": labels,
		})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(prDir, fmt.Sprintf("%d.json", pr.number)), data, 0o644))
	}
	require.NoError(t, os.WriteFile(filepath.Join(dir, "git-log.txt"), []byte(log.String()), 0o644))

	// git is only called as "git log <range> --pretty=...". curl's last argument
	// is the API URL, which ends in the PR number.
	writeScript(t, filepath.Join(bin, "git"), fmt.Sprintf("cat %q\n", filepath.Join(dir, "git-log.txt")))
	writeScript(t, filepath.Join(bin, "curl"), fmt.Sprintf("url=\"${@: -1}\"\ncat %q/\"${url##*/}\".json\n", prDir))

	output := filepath.Join(dir, "RELEASE_NOTES.md")
	cmd := exec.Command("bash", "generate-release-notes.sh", "-p", "v1.0.0", "-c", "v1.1.0", "-o", output)
	cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "GITHUB_TOKEN=fake")
	logs, err := cmd.CombinedOutput()
	require.NoError(t, err, "script failed:\n%s", logs)

	got, err := os.ReadFile(output)
	require.NoError(t, err)

	link := func(n int) string {
		return fmt.Sprintf("([#%d](https://github.com/kgateway-dev/kgateway/pull/%d))", n, n)
	}
	avatar := func(user string) string {
		return fmt.Sprintf(`<a href="https://github.com/%s"><img src="https://github.com/%s.png" width="50" alt="@%s"></a> `, user, user, user)
	}
	want := strings.Join([]string{
		"## Release Notes",
		"",
		"### Changes since v1.0.0",
		"",
		"#### Breaking Changes",
		"",
		"* Breaking and fix. " + link(4),
		"",
		"#### New Features",
		"",
		"* Body beats label. " + link(2),
		"* Deprecated alias. " + link(6),
		"",
		"#### Bug Fixes",
		"",
		"* Fix one. " + link(1),
		"* Label fills in for a test body. " + link(3),
		"* Body fix. " + link(5),
		"",
		"#### Documentation",
		"",
		"* Docs. " + link(15),
		"",
		"#### Cleanup",
		"",
		"* Commented kind ignored. " + link(7),
		"",
		"#### Dependency Updates",
		"",
		"* Bump things:",
		"  - a",
		"  - b",
		"  " + link(14),
		"",
		"#### Other Changes",
		"",
		"* No kind at all. " + link(10),
		"* Unknown kind. " + link(11),
		"",
		"## Contributors",
		"",
		"Thanks to all the contributors who made this release possible:",
		"",
		avatar("alice") + avatar("bob") + avatar("carol") + avatar("dave") + avatar("erin") +
			avatar("frank") + avatar("grace") + avatar("heidi") + avatar("ivan"),
		"",
	}, "\n")
	require.Equal(t, want, string(got), "script logs:\n%s", logs)

	// Notes left out for their kind are logged, so a release manager can see why.
	for _, n := range []int{8, 9, 16} {
		require.Contains(t, string(logs), fmt.Sprintf("Skipping PR #%d - its kind", n))
	}
}

func writeScript(t *testing.T, path, body string) {
	t.Helper()
	require.NoError(t, os.WriteFile(path, []byte("#!/usr/bin/env bash\n"+body), 0o755))
}

func atoiOrZero(s string) int {
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0
	}
	return n
}
