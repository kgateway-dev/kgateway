# Introduction

Kgateway maintains **releases through a GitHub-Actions + GoReleaser pipeline**. This guide provides step-by-step
instructions for creating a *minor* or a *patch* release.

> **Making any changes here?** See if you should update the issue template at
> [.github/ISSUE_TEMPLATE/RELEASE-REQUEST.md](/.github/ISSUE_TEMPLATE/RELEASE-REQUEST.md) to keep its checklist in sync.

## Background

Kgateway uses [Semantic Versioning 2.0.0](https://semver.org/) to communicate the impact of every release
(`MAJOR.MINOR.PATCH`). Artifacts (binaries, images, etc) are built by [GoReleaser](https://goreleaser.com/) and
published by a single [Release workflow](https://github.com/kgateway-dev/kgateway/actions/workflows/release.yaml)
that can be run on demand via `workflow_dispatch`. Each release starts by creating a
[tracking issue](https://github.com/kgateway-dev/kgateway/issues) (see [issue #11406](https://github.com/kgateway-dev/kgateway/issues/11406)
as an example) so that every task is visible and auditable.

## Prerequisites

After confirming that you have permissions to push to the Kgateway repo, set the
environment variables that will be used throughout the release workflow:

```bash
export MINOR=0
export REMOTE=origin
```

If needed, clone the [Kgateway repo](https://github.com/kgateway-dev/kgateway):

```bash
git clone -o ${REMOTE} https://github.com/kgateway-dev/kgateway.git && cd kgateway
```

### Minor Release

If the release branch **does not** exist, create one:

- Create a new release branch from the `main` branch. The branch should be named `v2.${MINOR}.x`, for example, `v2.0.x`:

    ```bash
    git checkout -b v2.${MINOR}.x
    ```

- Push the branch to the Kgateway repo:

    ```bash
    git push ${REMOTE} v2.${MINOR}.x
    ```

- On `main`, bump `ROLLING_MAIN_VERSION` in the [Makefile](../../Makefile) to the next minor's rolling tag via a PR (for example, after cutting `v2.3.x`, set it to `v2.4.0-main`), since `main` now tracks the next minor.
- On `main`, bump `gateway-api-version` in the [e2e test workflow](https://github.com/kgateway-dev/kgateway/blob/96403169afb6b0f4becb864b42d22fcf000033f7/.github/workflows/e2e.yaml#L129) to 1 version lower than what is used in go.mod (since this is an upgrade test)

- Add the new release branch to both CI workflows that hardcode a branch list. Neither discovers branches automatically, so a newly cut branch gets no coverage until it is listed:
  - [.github/workflows/osv-scanner.yaml](../../.github/workflows/osv-scanner.yaml): add it to the scheduled scan matrix (the `branches='[...]'` array) *and* the `workflow_dispatch` branch options.
    This allowlist is the single source of truth for which branches get scanned: tooling such as [`hack/osvtool`](../../hack/osvtool) and the `cve-bump` skill reads it rather than hardcoding the branch list, so keeping it current is all that is needed.
    An allowlisted branch that does not exist in the repository being scanned, and a release image that has not been published to its registry, are reported as annotations and skipped rather than failing the run.
    That keeps the scan green on forks, which carry only a subset of the release branches and publish no release images; on `kgateway-dev/kgateway` the same gaps are annotated at error level, so a newly cut branch that is missing a scan target is still visible in the run summary.
  - [.github/workflows/nightly-tests.yaml](../../.github/workflows/nightly-tests.yaml): add it to the scheduled `refs` array in the `determine_refs` job, which drives the nightly conformance, load, and e2e matrices.

### Retiring an LTS branch

When a release branch reaches end of life, remove it from the same two workflows it was added to when it was cut:

- [.github/workflows/osv-scanner.yaml](../../.github/workflows/osv-scanner.yaml): drop it from the scheduled `branches='[...]'` array and the `workflow_dispatch` options.
- [.github/workflows/nightly-tests.yaml](../../.github/workflows/nightly-tests.yaml): drop it from the scheduled `refs` array.

Both edits land on `main` only. Scheduled runs always use the workflow definition from the default branch even though they check out each ref, so removing a ref from `main`'s matrix retires it everywhere -- there is no corresponding change to make on the release branch itself.

Also delete any branch-specific workarounds that existed solely to keep the retired branch green.

Once a branch is retired it stops being scanned, so it no longer appears in `hack/osvtool` output and no longer needs CVE triage before a release.

### OSV scan and CVE triage

Before a release is cut, maintainers typically use the OSV scan results for the
branch that will be released and clear any open source-dependency findings that
would otherwise ship in the release artifact. The release workflow does not run
this triage for you, so it belongs in the release checklist.

If you are using Codex, Claude Code, etc., the `cve-bump` skill
(invoked with `@cve-bump`, `Clear CVEs`, etc. depending on the coding
agent) wraps this workflow and uses `hack/osvtool` as the canonical
entry point. For a manual run, start with the table view to see the
current branch state:

```bash
./hack/osvtool --table --target source --state todo
./hack/osvtool --table --target image --state todo
```

Use `--state todo` to focus on critical and high findings, or `--state open`
when you want the full severity picture. `hack/osvtool` reads the branch
allowlist from [.github/workflows/osv-scanner.yaml](../../.github/workflows/osv-scanner.yaml),
so the branches it checks stay aligned with the scheduled scan workflow.

For a specific release branch, pull the raw alerts and decide how each one will
be handled:

```bash
./hack/osvtool --raw --branch v2.3.x --target source --state todo
./hack/osvtool --raw --branch v2.3.x --target image --state todo
```

The usual outcomes are:

- bump a dependency to the first fixed version when the advisory has a fix
- update `osv-scanner.toml` only for confirmed false positives
- leave the finding open and defer the release if there is no safe fix yet

Once the dependency bumps or ignore-list updates land (for images, as
opposed to source code, note that this only happens upon release),
manually rerun the osv-scanner GitHub Action or wait for its nightly
run. Then rerun the skill or `hack/osvtool` for the release branch to
confirm the branch is clean enough to publish. If you add or retire a
release branch, update the allowlist in the OSV workflow before
relying on the scan results for that branch.

### Patch Release

A patch release is generated from an existing release branch, e.g. [v2.3.x](https://github.com/kgateway-dev/kgateway/commits/v2.3.x/).
After all the necessary backport pull requests have merged, you can proceed to the next section.

## Publish the Release

Navigate to the [Release workflow](https://github.com/kgateway-dev/kgateway/actions/workflows/release.yaml) page.

Use the "Run workflow" drop-down in the right corner of the page to dispatch a release, then:

- Select the branch to release from
  - Minor release: Select the `main` branch.
  - Patch release: Select the release branch, e.g. `v2.3.x`, that will be patched.
- Enter the version for the release to create, e.g. `v2.0.3`. Must be a `v`-prefixed semver with no
  build metadata (a `+` suffix is rejected because the version doubles as an image/chart tag). This
  will trigger the release process and result in a new GitHub release,
  [v2.0.3](https://github.com/kgateway-dev/kgateway/releases/tag/v2.0.3) for example.
- Optionally enable "Run load tests" to exercise the load suite against the staged artifacts. Its results do not gate the release.
- Leave "Allow missing previous version" unchecked unless the release is deliberately skipping a version.

The workflow builds and stages the images under a non-semver tag, runs the container-structure and
Gateway API conformance checks against that staged copy, and only if they pass does it promote the
images to the published tag and push the charts + create the GitHub release. A dispatch for a version
that already exists (as a git tag or GitHub release) fails fast and refuses to republish, so a completed
release can't be clobbered by a re-run — the re-run errors out instead.

The workflow generates release notes automatically (see [Release Notes](#release-notes) below).
Once the workflow completes, review the release notes on the GitHub release and edit the description
if anything was miscategorized.

## Release Notes

The Release workflow runs `make release-notes` automatically and the publish job wraps the output with
the welcome header and installation/quickstart footer (from `hack/release-notes/`) before creating the
GitHub release, so no manual step is required when cutting a release. Under the hood it invokes
[`hack/generate-release-notes.sh`](../../hack/generate-release-notes.sh), which:

- Finds all PR numbers from commit messages between the previous tag and the new release
- Fetches PR details via the GitHub API
- Extracts content from `release-note` code blocks in PR descriptions
- Categorizes entries by the `/kind` lines in the PR description, falling back to `kind/` labels when the description names none
  (breaking_change, feature, fix, deprecation, documentation, cleanup, install, bump). Notes from PRs whose only kinds are
  design, flake or test are left out, and a note with no kind at all goes under "Other Changes".

To preview release notes locally — for example to sanity-check what an upcoming release will include —
you can invoke the script directly:

```bash
GITHUB_TOKEN=<your_token> ./hack/generate-release-notes.sh -p v2.0.3 -c v2.1.0
```

This writes `_output/RELEASE_NOTES.md`. Run `./hack/generate-release-notes.sh --help` for all options.

## Verification

Verify the release has been published to the [releases page](https://github.com/kgateway-dev/kgateway/releases)
and contains the expected assets.

## Test

Follow the [quickstart guide](https://kgateway.dev/docs/quickstart/) to ensure the
steps work using the new release. **Note:** You need to manually replace the current version with the new version until
the documentation is updated in the next step.

## Update Documentation

The Kgateway documentation must be updated to reference the new version.

If needed, clone the [Kgateway.dev repo](https://github.com/kgateway-dev/kgateway.dev):

```bash
git clone -o $REMOTE https://github.com/kgateway-dev/kgateway.dev.git && cd kgateway.dev
```

### Latest Stable Versions
Bump the Kgateway version used by the docs. The following is an example of bumping from v2.0.3 to v2.0.4:

```bash
sed -i '' '1s/^2\.0\.3$/2.0.4/' assets/docs/versions/n-patch.md
```

Optionally, update the Gateway API version if Kgateway bumps this dependency. The following is an example
of bumping Gateway API from v1.2.1 to v1.3.0:

```bash
GW_API_VERSION=$(cd ../kgateway && go list -m sigs.k8s.io/gateway-api | awk '{print $2}' | sed 's/^v//' && cd ../kgateway.dev)
sed -i '' "1s/.*/${GW_API_VERSION}/" assets/docs/versions/k8s-gw-version.md
```

### Docs for previous Versions
The [kgateway.dev repo](https://github.com/kgateway-dev/kgateway.dev) does not use branches to support documentation for previous versions. It uses versioned folders and conrefs. See [PR 447](https://github.com/kgateway-dev/kgateway.dev/pull/447/files) as an example of updating v2.0.4 to v2.0.5 when v2.1.0 was the latest release.


### Push Changes (All Versions)
Sign, commit, and push the changes.

```shell
FORK=<name_of_my_fork>
git commit -s -m "Bumps Kgateway release version"
git push $FORK
```

Submit a pull request to merge the changes from your fork to the kgateway.dev upstream.

## Update Downstreams

The following projects consume Kgateway and should be updated or an issue created to reference
the new release (not required for a patch release):

- Create an issue and submit a pull request to [llm-d-infra](https://github.com/llm-d-incubation/llm-d-infra) to bump the Kgateway version.
  See [PR 146](https://github.com/llm-d-incubation/llm-d-infra/pull/146) as an example. **Note** The [quickstart](https://github.com/llm-d-incubation/llm-d-infra/tree/main/quickstart) guide should be tested with the new Kgateway version before submitting the PR.
