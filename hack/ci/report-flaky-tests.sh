#!/usr/bin/env bash

# Surface tests that failed and then passed on a rerun. --rerun-fails keeps the
# job green when that happens, which otherwise hides the flake in the log.
#
# Usage: report-flaky-tests.sh <gotestsum --rerun-fails-report file>
#
# Never fails the job. The file only exists if gotestsum reran something.
set -euo pipefail

report="${1:?usage: $0 <rerun report>}"
[[ -s "$report" ]] || exit 0

# Lines look like "<package>.<test>: 2 runs, 1 failures". A test that failed
# every run already fails the job, so only report those that passed at least once.
flaky="$(sed -nE 's/^(.*): ([0-9]+) runs, ([0-9]+) failures$/\1 \2 \3/p' "$report" | awk '$2 > $3')"
[[ -n "$flaky" ]] || exit 0

while read -r name runs failures; do
  echo "::warning title=Flaky test::${name} failed ${failures} of ${runs} runs, then passed"
done <<< "$flaky"

if [[ -n "${GITHUB_STEP_SUMMARY:-}" ]]; then
  {
    echo "### Flaky tests (passed only on rerun)"
    echo
    echo "| Test | Failures | Runs |"
    echo "|---|---|---|"
    while read -r name runs failures; do
      echo "| \`${name}\` | ${failures} | ${runs} |"
    done <<< "$flaky"
    echo
  } >> "$GITHUB_STEP_SUMMARY"
fi
