package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// fakeGitHub serves pull requests and issues from the GitHub REST API paths
// generateNotes reads, and 404 for anything else.
func fakeGitHub(t *testing.T, pulls, issues map[int]pullRequest) githubClient {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer test-token" {
			http.Error(w, "bad credentials: "+got, http.StatusUnauthorized)
			return
		}
		rest, _ := strings.CutPrefix(r.URL.Path, "/repos/kgateway-dev/kgateway/")
		kind, num, _ := strings.Cut(rest, "/")
		number, err := strconv.Atoi(num)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		items := map[string]map[int]pullRequest{"pulls": pulls, "issues": issues}[kind]
		pr, ok := items[number]
		if !ok {
			http.NotFound(w, r)
			return
		}
		pr.Number = number
		if err := json.NewEncoder(w).Encode(pr); err != nil {
			t.Errorf("encoding #%d: %v", number, err)
		}
	}))
	t.Cleanup(srv.Close)
	return githubClient{http: srv.Client(), baseURL: srv.URL, token: "test-token", owner: "kgateway-dev", repo: "kgateway"}
}

func newPR(author, body string, labels ...string) pullRequest {
	var pr pullRequest
	pr.Title = "a change"
	pr.Body = body
	pr.User.Login = author
	for _, l := range labels {
		pr.Labels = append(pr.Labels, struct {
			Name string `json:"name"`
		}{Name: l})
	}
	return pr
}

func TestGenerateNotes(t *testing.T) {
	note := func(text string) string { return "```release-note\n" + text + "\n```\n" }
	pulls := map[int]pullRequest{
		// The body's /kind lines decide; labels are only a fallback.
		1: newPR("alice", "/kind fix\n"+note("Fix one."), "kind/fix"),
		2: newPR("bob", "/kind feature\n"+note("Body beats label."), "kind/fix", "release-note"),
		3: newPR("carol", "/kind test\n"+note("Label fills in for a test body."), "kind/fix"),
		// Several kinds: the precedence order picks one, whatever the order given.
		4: newPR("alice", note("Breaking and fix."), "kind/fix", "kind/breaking_change"),
		5: newPR("dave", "/kind test\n/kind fix\n"+note("Body fix."), "release-note", "size/S"),
		// Body parsing: case, deprecated aliases, and HTML comments.
		6: newPR("dave", "/KIND New_Feature\n"+note("Deprecated alias.")),
		7: newPR("erin", "<!--\n/kind feature\n-->\n/kind cleanup\n"+note("Commented kind ignored.")),
		// Design, flake and test PRs are left out, from the body or a label.
		8:  newPR("erin", "/kind design\n"+note("Design note.")),
		9:  newPR("frank", note("Flake note."), "kind/flake"),
		16: newPR("frank", "/kind test\n"+note("Test note."), "kind/test"),
		// No usable kind anywhere: kept under Other Changes.
		10: newPR("grace", note("No kind at all.")),
		11: newPR("grace", "/kind bogus\n"+note("Unknown kind.")),
		// A bare /kind line is not a kind, even when the next paragraph starts with one.
		22: newPR("grace", "/kind\n\nfix the docs later.\n"+note("Bare kind line.")),
		// No note to publish.
		12: newPR("heidi", "/kind fix\n"+note("NONE"), "kind/fix"),
		13: newPR("heidi", "/kind fix\nno block"),
		// A release-note block inside an HTML comment does not count.
		17: newPR("heidi", "/kind fix\n<!--\n"+note("Template example.")+"-->\n"),
		// A misspelled tag is not a release-note block; a closing fence at the
		// end of the note's line still closes it.
		20: newPR("judy", "/kind fix\n```release-notes\nMisspelled tag.\n```\n"),
		21: newPR("judy", "/kind fix\n```release-note\nFence on the same line. ```\n"),
		// Multi-line notes keep their lines and put the link on its own line.
		14: newPR("ivan", "/kind bump\n"+note("Bump things:\n- a\n- b")),
		// Copilot is not listed as a contributor.
		15: newPR("Copilot", "/kind documentation\n"+note("Docs.")),
	}
	// #18 is an issue a commit mentions; #19 is neither a PR nor an issue.
	issues := map[int]pullRequest{18: newPR("alice", "An issue body.")}

	var log strings.Builder
	for n := range 23 {
		if n > 0 {
			fmt.Fprintf(&log, "change %d (#%d)\n\n", n, n)
		}
	}
	log.WriteString("chore: a commit with no PR number\n\nIt fixes #18 and mentions #5 again.\n")

	var logs strings.Builder
	got, err := generateNotes(context.Background(), fakeGitHub(t, pulls, issues), "v1.0.0", log.String(), &logs)
	require.NoError(t, err, "logs:\n%s", logs.String())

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
		"* Fence on the same line. " + link(21),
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
		"* Bare kind line. " + link(22),
		"",
		"## Contributors",
		"",
		"Thanks to all the contributors who made this release possible:",
		"",
		avatar("alice") + avatar("bob") + avatar("carol") + avatar("dave") + avatar("erin") +
			avatar("frank") + avatar("grace") + avatar("heidi") + avatar("ivan") + avatar("judy"),
		"",
	}, "\n")
	require.Equal(t, want, got, "logs:\n%s", logs.String())

	for _, line := range []string{
		"Skipping PR #8: its kinds (design) do not go in release notes",
		"Skipping PR #9: its kinds (flake) do not go in release notes",
		"Skipping PR #16: its kinds (test) do not go in release notes",
		"Skipping PR #18: no release note",
		"Skipping PR #20: no release note",
		"Skipping #19: no pull request or issue with that number",
		"WARNING: PR #10 has a release note",
		"WARNING: PR #22 has a release note",
	} {
		require.Contains(t, logs.String(), line)
	}
}

func TestGenerateNotesNoneFound(t *testing.T) {
	gh := fakeGitHub(t, map[int]pullRequest{1: newPR("alice", "/kind fix\n```release-note\nNONE\n```\n")}, nil)
	got, err := generateNotes(context.Background(), gh, "v1.0.0", "change (#1)", io.Discard)
	require.NoError(t, err)
	require.Equal(t, "## Release Notes\n\nNo release notes generated\n\n## Contributors\n\nThanks to all the contributors who made this release possible:\n\n"+
		`<a href="https://github.com/alice"><img src="https://github.com/alice.png" width="50" alt="@alice"></a> `+"\n", got)
}

func TestGenerateNotesAPIError(t *testing.T) {
	gh := fakeGitHub(t, nil, nil)
	gh.token = "wrong"
	_, err := generateNotes(context.Background(), gh, "v1.0.0", "change (#1)", io.Discard)
	require.ErrorContains(t, err, "401 Unauthorized")
}

func TestPRNumbers(t *testing.T) {
	log := "feat: thing (#12)\n\n[2.4] fix: other (#7, #9) (#30)\nsee (2 files) and #12 again\n"
	require.Equal(t, []int{7, 9, 12, 30}, prNumbers(log))
	require.Empty(t, prNumbers("no references here"))
}
