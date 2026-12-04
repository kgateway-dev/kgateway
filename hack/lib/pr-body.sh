# shellcheck shell=bash
# shellcheck disable=SC2034 # the arrays are read by the scripts that source this
# Parsing of the /kind lines and release-note block in a PR body. It is shared by
# check-pr-body.sh, which validates a PR before merge, and
# generate-release-notes.sh, which reads the same fields at release time, so the
# two cannot disagree about what a body says. Source this file; it defines
# functions and arrays only.

# Kinds that can carry a release note, in the order their sections appear in the
# generated notes. A PR may name several kinds; its note is filed under the first
# of these that is present, so this order doubles as precedence. Every entry
# needs a matching case in get_section_title in generate-release-notes.sh.
SECTION_ORDER=(breaking_change feature fix deprecation documentation cleanup install bump)

# Kinds that never carry a release note, as the PR template says. A PR whose
# only kinds are these has its note dropped from the release notes.
NO_NOTE_KINDS=(design flake test)

# Every kind a PR may name, matching kgateway-dev/pr-kind-labeler.
SUPPORTED_KINDS=("${SECTION_ORDER[@]}" "${NO_NOTE_KINDS[@]}")

# Print a PR body with Windows line endings and HTML comments removed, so the
# commented-out examples in the PR template do not count.
function strip_pr_body() {
    printf '%s\n' "$1" | tr -d '\r' | perl -0pe 's/<!--.*?-->//gs'
}

# Print the kinds named by "/kind <kind>" lines in a PR body, one per line, as
# kind/<kind> so they read like labels. The parsing mirrors
# kgateway-dev/pr-kind-labeler, including its deprecated aliases.
function body_kinds() {
    strip_pr_body "$1" | \
        sed -nE 's#^/[kK][iI][nN][dD][[:space:]]+([A-Za-z0-9_/-]+).*#\1#p' | \
        tr '[:upper:]' '[:lower:]' | \
        sed -e 's#^new_feature$#feature#' -e 's#^bug_fix$#fix#' -e 's#^#kind/#'
}

# Print the "# Description" section of a PR body, trimmed: everything after that
# heading up to the next top-level "# " heading. Prints nothing if the section is
# missing or empty. Matches the check kgateway-dev/pr-kind-labeler made.
function description_section() {
    strip_pr_body "$1" | perl -0ne 'if (/^#[ \t]*Description[ \t]*\n(.*?)(?=^#[ \t]|\z)/sm) { (my $d = $1) =~ s/\A\s+|\s+\z//g; print $d }'
}

# Succeed if a PR body has a "# Description" heading, even with nothing under it.
function has_description_heading() {
    strip_pr_body "$1" | grep -qE '^#[[:space:]]*Description[[:space:]]*$'
}

# Succeed if a PR body has a ```release-note fence, even an empty one.
function has_release_note_block() {
    strip_pr_body "$1" | grep -qE '^[[:space:]]*```release-note[[:space:]]*$'
}

# Print the contents of the first ```release-note block in a PR body, trimmed.
# Prints nothing if there is no block or it is empty.
function extract_release_note() {
    local body line in_block=0 note=""
    body=$(strip_pr_body "$1")

    while IFS= read -r line; do
        if [[ "$line" =~ ^[[:space:]]*\`\`\`release-note[[:space:]]*$ ]]; then
            in_block=1
        elif [[ "$line" =~ ^[[:space:]]*\`\`\`[[:space:]]*$ ]] && [ "$in_block" -eq 1 ]; then
            break
        elif [ "$in_block" -eq 1 ]; then
            if [ -n "$note" ]; then
                note+=$'\n'
            fi
            note+="$line"
        fi
    done <<< "$body"

    # Trim leading/trailing whitespace while preserving internal formatting
    echo "$note" | sed -e 's/^[[:space:]]*//' -e 's/[[:space:]]*$//'
}

# Succeed if a release note is empty or "NONE", in any case.
function is_none_release_note() {
    local normalized
    normalized=$(echo "$1" | tr '[:upper:]' '[:lower:]' | sed -e 's/^[[:space:]]*//' -e 's/[[:space:]]*$//')
    [ -z "$normalized" ] || [ "$normalized" = "none" ]
}

# Succeed if a newline-separated list of label names holds kind/<k> for some k
# in the named array.
function has_kind_from() {
    local labels="$1" kind label
    local -n kinds_ref="$2"
    for kind in "${kinds_ref[@]}"; do
        while IFS= read -r label; do
            if [ "$label" = "kind/$kind" ]; then
                return 0
            fi
        done <<< "$labels"
    done
    return 1
}
