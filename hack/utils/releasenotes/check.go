package main

import (
	"fmt"
	"strings"
)

// checkPRBody returns every problem with a PR description that would stop the
// release notes from using it: a missing or empty Description section, a
// missing or unsupported /kind, a missing or empty release-note block, or a
// real note on a PR whose kinds never go in release notes.
func checkPRBody(raw string) []string {
	body := parsePRBody(raw)
	supported := strings.Join(supportedKinds(), " ")
	var problems []string

	if text, hasHeading := body.description(); !hasHeading {
		problems = append(problems, `No "# Description" section found. Add one, as in the PR template, explaining the change.`)
	} else if text == "" {
		problems = append(problems, `The "# Description" section is empty. Explain what the change does and why.`)
	}

	kinds := body.kinds()
	if len(kinds) == 0 {
		problems = append(problems, fmt.Sprintf(`No /kind line found. Add one on its own line, outside the HTML comments, such as "/kind fix". Supported kinds: %s.`, supported))
	}
	for _, kind := range kinds {
		if !strings.Contains(" "+supported+" ", " "+kind+" ") {
			problems = append(problems, fmt.Sprintf(`Unsupported "/kind %s". Supported kinds: %s.`, kind, supported))
		}
	}

	note, hasBlock := body.releaseNote()
	switch {
	case !hasBlock:
		problems = append(problems, "No release-note block found. Add a fenced block that starts with ```release-note, holding one user-facing sentence, or NONE if the change needs no release note.")
	case note == "":
		problems = append(problems, "The release-note block is empty. Write one user-facing sentence, or NONE if the change needs no release note.")
	case !isNone(note) && len(kinds) > 0 && pickSection(kinds) == "" && hasNoNoteKind(kinds):
		problems = append(problems, fmt.Sprintf("The release note would be dropped: /kind %s PRs do not go in release notes. Use NONE, or add the kind the note belongs under.", strings.Join(noNoteKinds, " ")))
	}
	return problems
}
