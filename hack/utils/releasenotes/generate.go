package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// pullRequest holds the fields of a GitHub pull request (or issue) that the
// release notes use.
type pullRequest struct {
	Number int    `json:"number"`
	Title  string `json:"title"`
	Body   string `json:"body"`
	User   struct {
		Login string `json:"login"`
	} `json:"user"`
	Labels []struct {
		Name string `json:"name"`
	} `json:"labels"`
}

// githubClient fetches pull requests from the GitHub REST API.
type githubClient struct {
	http    *http.Client
	baseURL string // API root, such as https://api.github.com
	token   string
	owner   string
	repo    string
}

var errNotFound = errors.New("not found")

func (c githubClient) get(ctx context.Context, path string, out any) error {
	url := fmt.Sprintf("%s/repos/%s/%s/%s", strings.TrimSuffix(c.baseURL, "/"), c.owner, c.repo, path)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return errNotFound
	}
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("GET %s: %s: %s", url, resp.Status, strings.TrimSpace(string(msg)))
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// pullRequest fetches a pull request, falling back to the issue with that
// number. It returns errNotFound if neither exists.
func (c githubClient) pullRequest(ctx context.Context, number int) (pullRequest, error) {
	var pr pullRequest
	err := c.get(ctx, "pulls/"+strconv.Itoa(number), &pr)
	if errors.Is(err, errNotFound) {
		err = c.get(ctx, "issues/"+strconv.Itoa(number), &pr)
	}
	return pr, err
}

var prNumberRE = regexp.MustCompile(`#(\d+)`)

// prNumbers returns the distinct #N references in a git log, sorted.
func prNumbers(log string) []int {
	var numbers []int
	for _, m := range prNumberRE.FindAllStringSubmatch(log, -1) {
		n, err := strconv.Atoi(m[1])
		if err == nil && !slices.Contains(numbers, n) {
			numbers = append(numbers, n)
		}
	}
	slices.Sort(numbers)
	return numbers
}

// gitLog returns the subjects and bodies of the commits in from..to.
func gitLog(ctx context.Context, from, to string) (string, error) {
	// --end-of-options keeps a ref that starts with "-" from being read as an
	// option; exec passes the range as one argument, never through a shell.
	out, err := exec.CommandContext(ctx, "git", "log", "--pretty=format:%s%n%b", "--end-of-options", from+".."+to).Output() //nolint:gosec // see above
	if err != nil {
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
			return "", fmt.Errorf("git log %s..%s: %w: %s", from, to, err, strings.TrimSpace(string(exitErr.Stderr)))
		}
		return "", fmt.Errorf("git log %s..%s: %w", from, to, err)
	}
	return string(out), nil
}

// sectionFor decides where a PR's release note goes. The /kind lines in the PR
// body decide; its kind/* labels are a fallback for a body that names no kind
// with a section. It returns "" with a reason when the note is left out, and
// uncategorized when the PR names no usable kind at all.
func sectionFor(body prBody, labels []string) (section, skipReason string) {
	bodyKinds := body.kinds()
	var labelKinds []string
	for _, l := range labels {
		if kind, ok := strings.CutPrefix(l, "kind/"); ok {
			labelKinds = append(labelKinds, kind)
		}
	}
	if s := pickSection(bodyKinds); s != "" {
		return s, ""
	}
	if s := pickSection(labelKinds); s != "" {
		return s, ""
	}
	// Judge design, flake and test by the same source the section would have
	// come from: the body when it names any kind, the labels otherwise.
	source := bodyKinds
	if len(source) == 0 {
		source = labelKinds
	}
	if hasNoNoteKind(source) {
		return "", fmt.Sprintf("its kinds (%s) do not go in release notes", strings.Join(source, ", "))
	}
	return uncategorized, ""
}

// formatNote renders one release note as a markdown list item with a link to
// its PR. Continuation lines of a multi-line note are indented under the item,
// and the link goes on its own line.
func formatNote(note, link string) string {
	lines := strings.Split(note, "\n")
	if len(lines) == 1 {
		return fmt.Sprintf("* %s %s\n", note, link)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "* %s\n", lines[0])
	for _, line := range lines[1:] {
		fmt.Fprintf(&b, "  %s\n", line)
	}
	fmt.Fprintf(&b, "  %s\n", link)
	return b.String()
}

// generateNotes builds the release notes for the PRs referenced in log, the
// commits since previousTag. Progress and warnings go to logw.
func generateNotes(ctx context.Context, gh githubClient, previousTag, log string, logw io.Writer) (string, error) {
	notes := map[string][]string{}
	contributors := map[string]bool{}

	for _, number := range prNumbers(log) {
		pr, err := gh.pullRequest(ctx, number)
		if errors.Is(err, errNotFound) {
			fmt.Fprintf(logw, "Skipping #%d: no pull request or issue with that number\n", number)
			continue
		}
		if err != nil {
			return "", err
		}
		if login := pr.User.Login; login != "" && login != "Copilot" {
			contributors[login] = true
		}

		body := parsePRBody(pr.Body)
		note, _ := body.releaseNote()
		if isNone(note) {
			fmt.Fprintf(logw, "Skipping PR #%d: no release note\n", number)
			continue
		}
		labels := make([]string, 0, len(pr.Labels))
		for _, l := range pr.Labels {
			labels = append(labels, l.Name)
		}
		section, skipReason := sectionFor(body, labels)
		if section == "" {
			fmt.Fprintf(logw, "Skipping PR #%d: %s\n", number, skipReason)
			continue
		}
		if section == uncategorized {
			fmt.Fprintf(logw, "WARNING: PR #%d has a release note but no /kind or kind label that carries one; filed under %s\n", number, sectionTitles[uncategorized])
		}
		fmt.Fprintf(logw, "Found PR #%d (%s): %s\n", number, section, pr.Title)
		link := fmt.Sprintf("([#%d](https://github.com/%s/%s/pull/%d))", number, gh.owner, gh.repo, number)
		notes[section] = append(notes[section], formatNote(note, link))
	}

	var b strings.Builder
	b.WriteString("## Release Notes\n\n")
	if len(notes) == 0 {
		b.WriteString("No release notes generated\n")
	} else {
		fmt.Fprintf(&b, "### Changes since %s\n", previousTag)
		for _, section := range append(slices.Clone(sectionOrder), uncategorized) {
			if len(notes[section]) == 0 {
				continue
			}
			fmt.Fprintf(&b, "\n#### %s\n\n", sectionTitles[section])
			for _, n := range notes[section] {
				b.WriteString(n)
			}
		}
	}

	if len(contributors) > 0 {
		names := make([]string, 0, len(contributors))
		for name := range contributors {
			names = append(names, name)
		}
		slices.SortFunc(names, func(a, b string) int { return strings.Compare(strings.ToLower(a), strings.ToLower(b)) })
		b.WriteString("\n## Contributors\n\nThanks to all the contributors who made this release possible:\n\n")
		for _, name := range names {
			fmt.Fprintf(&b, `<a href="https://github.com/%s"><img src="https://github.com/%s.png" width="50" alt="@%s"></a> `, name, name, name)
		}
		b.WriteString("\n")
	}
	return b.String(), nil
}
