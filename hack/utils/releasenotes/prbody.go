package main

import (
	"regexp"
	"slices"
	"strings"
)

// sectionOrder lists the kinds that carry a release note, in the order their
// sections appear in the generated notes. A PR may name several kinds; its note
// is filed under the first of these it names, so this order is also precedence.
var sectionOrder = []string{"breaking_change", "feature", "fix", "deprecation", "documentation", "cleanup", "install", "bump"}

// noNoteKinds never carry a release note, as the PR template says. A PR whose
// only kinds are these has its note left out of the release notes.
var noNoteKinds = []string{"design", "flake", "test"}

// uncategorized is the section for notes whose PR names no kind at all. It is
// not a kind a PR can name.
const uncategorized = "uncategorized"

var sectionTitles = map[string]string{
	"breaking_change": "Breaking Changes",
	"feature":         "New Features",
	"fix":             "Bug Fixes",
	"deprecation":     "Deprecations",
	"documentation":   "Documentation",
	"cleanup":         "Cleanup",
	"install":         "Installation Changes",
	"bump":            "Dependency Updates",
	uncategorized:     "Other Changes",
}

// deprecatedKinds maps old kind names to their replacements.
var deprecatedKinds = map[string]string{"new_feature": "feature", "bug_fix": "fix"}

// The patterns match kgateway-dev/pr-kind-labeler, which this check replaced,
// with two exceptions. The kind must be on the same line as "/kind", so a bare
// "/kind" line followed by prose is not read as a kind. The release-note tag
// must be followed by whitespace, so a "release-notes" tag is not read as a
// note starting with "s". The closing fence is deliberately not anchored to its
// own line: some merged PRs, such as #13272, close it at the end of the note's
// last line.
var (
	commentRE            = regexp.MustCompile(`(?s)<!--.*?-->`)
	kindRE               = regexp.MustCompile(`(?im)^/kind[ \t]+([a-z0-9_/-]+)`)
	releaseNoteRE        = regexp.MustCompile("(?s)```release-note\\s+(.*?)\\s*```")
	descriptionRE        = regexp.MustCompile(`(?sm)^#[ \t]*Description[ \t]*\n(.*?)(?:^#[ \t]|\z)`)
	descriptionHeadingRE = regexp.MustCompile(`(?m)^#[ \t]*Description[ \t]*$`)
)

// prBody is a PR description with Windows line endings and HTML comments
// removed, so the commented-out examples in the PR template do not count.
type prBody string

func parsePRBody(body string) prBody {
	body = strings.ReplaceAll(body, "\r\n", "\n")
	return prBody(commentRE.ReplaceAllString(body, ""))
}

// kinds returns the kinds named by "/kind <kind>" lines, lowercased, with
// deprecated names replaced, in order of appearance and without duplicates.
func (b prBody) kinds() []string {
	var kinds []string
	for _, m := range kindRE.FindAllStringSubmatch(string(b), -1) {
		kind := strings.ToLower(m[1])
		if replacement, ok := deprecatedKinds[kind]; ok {
			kind = replacement
		}
		if !slices.Contains(kinds, kind) {
			kinds = append(kinds, kind)
		}
	}
	return kinds
}

// releaseNote returns the trimmed contents of the first ```release-note block,
// and whether there is such a block at all.
func (b prBody) releaseNote() (string, bool) {
	m := releaseNoteRE.FindStringSubmatch(string(b))
	if m == nil {
		return "", false
	}
	return strings.TrimSpace(m[1]), true
}

// description returns the trimmed "# Description" section: everything after
// that heading up to the next top-level "# " heading. hasHeading reports
// whether the heading is there at all.
func (b prBody) description() (text string, hasHeading bool) {
	if !descriptionHeadingRE.MatchString(string(b)) {
		return "", false
	}
	m := descriptionRE.FindStringSubmatch(string(b))
	if m == nil {
		return "", true
	}
	return strings.TrimSpace(m[1]), true
}

// isNone reports whether a release note is empty or "NONE", in any case.
func isNone(note string) bool {
	note = strings.TrimSpace(note)
	return note == "" || strings.EqualFold(note, "none")
}

// pickSection returns the highest-precedence kind in kinds that carries a
// release note, or "" if there is none.
func pickSection(kinds []string) string {
	for _, kind := range sectionOrder {
		if slices.Contains(kinds, kind) {
			return kind
		}
	}
	return ""
}

func hasNoNoteKind(kinds []string) bool {
	return slices.ContainsFunc(kinds, func(k string) bool { return slices.Contains(noNoteKinds, k) })
}

func supportedKinds() []string {
	return slices.Concat(sectionOrder, noNoteKinds)
}
