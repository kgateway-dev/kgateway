# actionlint tool module

This module pins [actionlint](https://github.com/rhysd/actionlint), which
`make lint-actions` uses to check the GitHub Actions workflows. The Makefile
runs it with:

```make
ACTION_LINT ?= go tool -modfile tools/actionlint/go.mod actionlint
```

That is the same `-modfile` setup golangci-lint, yamlfmt and goreleaser use
with `tools/go.mod`. `make mod-download` and `make mod-tidy` include this
module.

## Why actionlint has its own module

actionlint used to be a `tool` in the root `go.mod`, so it was built against
the root module's dependency versions. That broke when the OpenTelemetry
v1.48.0 CVE bump pulled in `github.com/grpc-ecosystem/grpc-gateway/v2`
v2.34.0, which requires `go.yaml.in/yaml/v4` v4.0.0.

go-yaml changed its error API partway through the v4 release candidates
(`TypeError.Errors` became `[]string`, and `yaml.ParserError` was removed).
actionlint targets v4.0.0-rc.2/rc.3. No actionlint version compiles against
yaml v4.0.0-rc.6 or later: v1.7.8, v1.7.12 (the latest release as of
2026-12-30) and the unreleased `main` branch all fail with errors like:

```text
actionlint@v1.7.8/action_metadata.go:250:22: te.Errors[0].Error undefined (type string has no field or method Error)
actionlint@v1.7.8/parse.go:1407:26: undefined: yaml.ParserError
```

`tools/go.mod` can't host it either, because it already selects yaml v4.0.0-rc.6.
We don't downgrade dependencies, so actionlint gets its own module graph here,
where it keeps the yaml version it was built for.

The OSV source scan (`make osv-scan`, and the OSV scan workflow) scans this
`go.mod` too, so its dependencies need CVE bumps like any other module. Keep
`golang.org/x/sys` at or above the root module's version.

## When this can move back to the root module

When an actionlint release requires `go.yaml.in/yaml/v4` v4.0.0 or later
(that is, at least the version the root module selects). Upstream PR
[rhysd/actionlint#783](https://github.com/rhysd/actionlint/pull/783)
("Update go.yaml.in/yaml/v4 to v4.0.0") does this, but it was still unmerged
on 2026-12-30.

Check the latest release:

```sh
go mod download -json github.com/rhysd/actionlint@latest | jq -r .GoMod | xargs grep go.yaml.in/yaml/v4
go list -m go.yaml.in/yaml/v4   # run from the repository root: the version root selects
```

Moving back is optional. Keeping actionlint here also stops a future root
dependency bump from breaking `make lint-actions` again.

### How to move it back

From the repository root:

1. Add actionlint back as a root tool, at a release that supports the root's
   yaml version:

   ```sh
   go get -tool github.com/rhysd/actionlint/cmd/actionlint@<version>
   go mod tidy
   go build tool   # every root tool, including actionlint, must compile
   ```

2. In the `Makefile`:
   - set `ACTION_LINT ?= go tool github.com/rhysd/actionlint/cmd/actionlint`;
   - remove `cd tools/actionlint && go mod download` from `mod-download`;
   - remove the `Tidying actionlint...` line from `mod-tidy`.
3. Delete the `tools/actionlint/` directory.
4. Run `make lint-actions`, `make mod-tidy` (it must change nothing),
   `make generate-licenses` and `make osv-scan`.

## actionlint's maintenance status

As of 2026-12-30, actionlint is effectively unmaintained:

- The last release is v1.7.12 (2026-03-30), and the last commit was in
  April 2026.
- In October 2026 the author posted on Mastodon that they can't spend time on
  actionlint, and pointed people to a fork. Users discuss forks in
  [rhysd/actionlint#719](https://github.com/rhysd/actionlint/issues/719).

v1.7.8 still works for us. The risk of staying on it is that it falls further
behind GitHub: new workflow syntax, runner labels or action inputs it doesn't
know about will show up as false errors. That is the signal to switch.

## Alternatives

Status as of 2026-12-30. None of these has been run against kgateway's
workflows yet.

| Tool | Status | Fit |
|---|---|---|
| [kjanat/actionlint](https://github.com/kjanat/actionlint) | The fork most people in #719 point to. Active: v1.17.1 (2026-11-09), dependency bumps by Renovate. | The easiest swap: still Go with the same checks and CLI, under the module path `actionlint.kjanat.dev/v2`. Supply-chain concerns: essentially one maintainer, and it depends on that maintainer's own forks of go-yaml and wazero. GitHub can't identify its license ("Other"), so check it before adopting. |
| [jdx/arbitre](https://github.com/jdx/arbitre) (formerly jactionlint) | Very active: v3.2.0 (2026-12-26), several releases a month. MIT license. Maintained by jdx, the author of mise. | Started as an actionlint fork and is now a Rust rewrite. It aims to cover actionlint's checks plus zizmor-style security checks. It can't run through `go tool`, so it would be installed as a binary pinned by version and checksum in the Makefile or CI. The strongest long-term option, but young (v3.0.0 was released 2026-12-17), so compare its findings with actionlint's before switching. |
| [zizmor](https://github.com/zizmorcore/zizmor) | Very active, widely used. | A security auditor for workflows (template injection, broad permissions, unpinned actions). It doesn't type-check expressions or validate syntax the way actionlint does, so it would run alongside actionlint, not replace it. |
| [ghalint](https://github.com/suzuki-shunsuke/ghalint), [poutine](https://github.com/boostsecurityio/poutine) | Active. | Policy and supply-chain checks only. Not a replacement for actionlint. |

Suggested path:

1. Keep actionlint v1.7.8 here while it works.
2. When it starts flagging valid workflows, or if we want to move sooner, run
   jdx/arbitre on `.github/workflows`, compare the results with actionlint's,
   and switch `ACTION_LINT` to a pinned arbitre binary if they hold up. This
   module can then be removed.
3. Consider zizmor separately for workflow security checks.
