#!/usr/bin/env bash
# Check that a PR body has a filled-in "# Description" section, valid /kind
# lines and a usable release-note block. The last two are the fields
# generate-release-notes.sh reads at release time. Exits 1 and prints every
# problem found if the body is not valid.
#
# The body comes from the PR_BODY environment variable, not an argument, so CI
# can pass it without the shell ever expanding it.
#
# Usage: PR_BODY="$(cat body.md)" hack/check-pr-body.sh

set -o errexit
set -o nounset
set -o pipefail

# shellcheck source=hack/lib/pr-body.sh
source "$(dirname "${BASH_SOURCE[0]}")/lib/pr-body.sh"

if [ -z "${PR_BODY+set}" ]; then
    echo "PR_BODY is not set" >&2
    exit 2
fi

ERRORS=()

function fail() {
    ERRORS+=("$1")
}

if ! has_description_heading "$PR_BODY"; then
    fail "No \"# Description\" section found. Add one, as in the PR template, explaining the change."
elif [ -z "$(description_section "$PR_BODY")" ]; then
    fail "The \"# Description\" section is empty. Explain what the change does and why."
fi

KINDS=$(body_kinds "$PR_BODY")
SUPPORTED="${SUPPORTED_KINDS[*]}"

if [ -z "$KINDS" ]; then
    fail "No /kind line found. Add one on its own line, outside the HTML comments, such as \"/kind fix\". Supported kinds: ${SUPPORTED}."
else
    while IFS= read -r kind; do
        if ! has_kind_from "$kind" SUPPORTED_KINDS; then
            fail "Unsupported \"/kind ${kind#kind/}\". Supported kinds: ${SUPPORTED}."
        fi
    done <<< "$KINDS"
fi

if ! has_release_note_block "$PR_BODY"; then
    fail "No release-note block found. Add a fenced block that starts with \`\`\`release-note, holding one user-facing sentence, or NONE if the change needs no release note."
else
    NOTE=$(extract_release_note "$PR_BODY")
    if [ -z "$NOTE" ]; then
        fail "The release-note block is empty. Write one user-facing sentence, or NONE if the change needs no release note."
    elif ! is_none_release_note "$NOTE" && [ -n "$KINDS" ] && \
        ! has_kind_from "$KINDS" SECTION_ORDER && has_kind_from "$KINDS" NO_NOTE_KINDS; then
        fail "The release note would be dropped: /kind ${NO_NOTE_KINDS[*]} PRs do not go in release notes. Use NONE, or add the kind the note belongs under."
    fi
fi

if [ "${#ERRORS[@]}" -gt 0 ]; then
    for err in "${ERRORS[@]}"; do
        if [ "${GITHUB_ACTIONS:-}" = "true" ]; then
            echo "::error title=PR description::${err}"
        else
            echo "ERROR: ${err}" >&2
        fi
    done
    exit 1
fi

echo "PR description OK: a Description section, kinds $(echo "$KINDS" | sed 's#^kind/##' | tr '\n' ' ')and a release-note block."
