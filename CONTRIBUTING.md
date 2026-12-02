# Contributing

This is a personal, solo-maintained project, but the setup here is real and
usable if you want to run it locally, poke at the code, or send a fix.

## Toolchain

- Go, version from [`go.mod`](go.mod) (currently 1.27+). CI, the release job and
  the Go hooks run 1.27.2, one patch ahead of `go.mod`, until `golangci-lint`
  ships a release built with it (see the comment in `ci.yml`).
- [bun](https://bun.sh) 1.3.x — not 1.4+. Bun 1.4 defaults to a
  `bun.lock` format Dependabot's own bun updater can't read yet; see the
  comment in [`web/package.json`](web/package.json).
- [golangci-lint](https://golangci-lint.run) v2, run from the image pinned in
  [`scripts/lint-tool.sh`](scripts/lint-tool.sh), which the hook and CI share,
  as they do for `hadolint`.
- [Playwright](https://playwright.dev) needs a Chromium download the first
  time you run the E2E suite on your own machine:
  `cd web && bunx playwright install --with-deps chromium`. CI doesn't: the
  `e2e` job and the release workflow's screenshot job run in the prebuilt
  [`ghcr.io/alrayyes/ci-playwright`](https://github.com/alrayyes/ci-playwright)
  image, which carries the browsers, Bun, git and the GitHub CLI. Its tag must equal the
  `@playwright/test` version in `web/bun.lock`, and its digest is pinned in
  [`ci.yml`](.github/workflows/ci.yml) and
  [`release.yml`](.github/workflows/release.yml).
  `.github/scripts/playwright-image.test.sh` fails the `changes` job and the
  pre-push hook when they drift, so a Playwright bump changes the lockfile and
  both image lines together.
- Docker — used to build or test the container image, and to run every Go
  git hook below against a pinned `go`/`golangci-lint`, not whatever's on
  your `PATH`.

## Building

```sh
(cd web && bun install --frozen-lockfile && bun run build)
go build -o pipeline-analytics ./cmd/pipeline-analytics
```

The frontend has to build first — `web/vite.config.ts`'s adapter writes
straight into `internal/webassets/dist`, which the Go binary embeds via
`go:embed`.

`bun run build` and `bun run dev` first run `web/scripts/generate-releases.ts`,
which turns `CHANGELOG.md` into `releases.json` for the release history page.
That file is generated and not committed; edit the changelog, not the JSON.

The build also runs `@codecov/vite-plugin`, which uploads bundle analysis to
Codecov. CI passes it the `CODECOV_TOKEN` secret that coverage and test results
already use. With no token (a local build, a fork, a Dependabot run) the plugin
does a dry run and uploads nothing, so the build is unchanged.

The dashboard also registers
[WebMCP](https://github.com/webmachinelearning/webmcp) tools on mount (see
`web/src/lib/webmcpOperations.ts` for the list), so an in-browser agent sharing
the page can read the same data it renders. A tool that acts on a forge,
registers a repository or deletes data asks the person at the keyboard to
confirm each call first. This is feature-detected
(`web/src/lib/webmcpTools.ts`) and safe to ignore — WebMCP is a pre-stable
draft with no browser shipping it stably yet, and registration is a no-op
everywhere else.

Each tool's input schema is generated from the OpenAPI operation it wraps and
committed as `web/src/lib/webmcpSchemas.generated.ts`. After you change a
parameter in `openapi/openapi.yaml`, run `bun scripts/generate-webmcp-schemas.ts`
in `web/`; the unit tests fail until you do.

## Testing and linting

Go:

```sh
go build ./...
go vet ./...
go test -race -cover ./...
go mod tidy -diff
golangci-lint run ./...
```

The code that decodes data we don't control has fuzz tests: the webhook
signature and event decoders, the GitHub and Forgejo response decoders, the
webhook endpoint and the MCP endpoint. `go test` replays their seeds and any
committed crasher. To hunt for new inputs, run one for a while:

```sh
go test ./internal/ingestion -run '^$' -fuzz '^FuzzProcessGitHubEvent$' -fuzztime 1m
```

The `Fuzz` workflow does that for every target weekly, and on demand from the
Actions tab. A crash uploads the input Go wrote under `testdata/fuzz/`, and committing
that file with the fix keeps it as a regression test.

Frontend (from `web/`):

```sh
bun run check          # svelte-check
bun run lint           # biome
bun run test           # unit and component tests (bun:test)
bun run test:coverage  # same, plus a coverage report and `junit.xml`
bun run test:mutation  # mutation testing (Stryker), fails on a surviving mutant
bun run build          # also uploads bundle analysis when CODECOV_TOKEN is set
bun audit
bun run test:e2e        # Playwright, builds the real binary and runs against it
./scripts/lighthouse.sh # Lighthouse CI on /login and the signed-in pages, builds the real binary too
```

A component test (`*.dom.test.ts`, next to the page it covers) mounts the real page in a
happy-dom document and fakes the network, so a page's own wiring (what a control asks the
server for, what it shows when there is nothing or the request fails) is checked in
milliseconds instead of through a browser. A test file opts in by importing
`test/dom.ts` first; the others run without a `window`. The suite runs with Bun's
`browser` export condition, which Svelte needs to mount. Playwright keeps one journey per
flow, which proves the wiring against the real server once.

`test:mutation` runs against
[`@hughescr/stryker-bun-runner`](https://github.com/hughescr/stryker-bun-runner),
the actively maintained one of the two community `Stryker` runners for Bun
(no official one exists yet) -- see `stryker.conf.mjs` for why.

OpenAPI spec:

```sh
bunx @redocly/cli lint
bunx spectral lint openapi/openapi.yaml
```

Redocly checks the spec is correct; Spectral adds the OWASP API security
rules. Only its error-severity findings fail, and
[`.spectral.yaml`](.spectral.yaml) gives the reason for every rule it disables.

Run the same commands CI runs — [`.github/workflows/ci.yml`](.github/workflows/ci.yml)
is the source of truth if anything here drifts from it.

## Local hooks

`bun install` at the repo root (`prepare` script) installs
[lefthook](https://github.com/evilmartians/lefthook)'s git hooks; run
`bunx lefthook install` yourself if you skipped that step. What each hook
runs, straight from [`lefthook.yml`](lefthook.yml):

- **`pre-commit`** (staged files only, fixes and restages): `gitleaks` on the staged
  changes, `gofmt`, `go mod edit -fmt go.mod`, `biome check --write` for `web/`,
  `sort-package-json`, Prettier/`markdownlint` for Markdown, and Vale on the
  prose files CI gates. Every job takes the staged files, so an unrelated
  dirty file can't fail a commit, and builds wait for `pre-push`.
- **`commit-msg`**: [commitlint](https://commitlint.js.org) against
  `@commitlint/config-conventional`.
- **`pre-push`** (whole tree, never writes): `gitleaks` over the history, `go vet`, `go test -race -cover`,
  `go mod tidy -diff`, `golangci-lint run` -- the Go commands run
  through Docker (`golang:<go.mod's version>-bookworm`,
  `scripts/lint-tool.sh`'s pinned golangci-lint) so the version checking your push
  is always the one the repo declares, not whatever your package manager
  last updated -- plus `sort-package-json --check`, `bun run check`,
  `bun run lint`, `bun run test`, `bun run test:mutation`, `docker build`,
  `hadolint`, `goreleaser check`, Redocly, the `go.mod` formatting check
  and the Markdown/prose checks.

`gitleaks` runs from the image pinned in
[`.github/workflows/gitleaks.yml`](.github/workflows/gitleaks.yml) through
`scripts/hook-tool.sh`, so Docker is all it needs. CI runs the same image over the
full history on every pull request.

The Go hooks create `~/.cache/go-build-docker` and the other cache
directories themselves, so Docker doesn't create them as root on a clean
machine. lefthook prints nothing for a passing hook and the full output
for a failing one (`output: [failure]`).

Two CI checks have no hook, on purpose: `govulncheck` and `bun audit`.
Both read advisory databases that change without a commit, so a local pass
proves nothing the pipeline won't re-check. `lefthook.yml` says so too, and
`.github/scripts/lefthook-parity.test.sh` fails when any other check loses
its hook. To run the Go one yourself, paste `govulncheck ./...` from the
repository root.

In CI both run as a gate through the shared `alrayyes/advisory-scan` action: a
pull request fails only on an advisory it introduces over its base, so a newly
published advisory never turns an unrelated pull request red. The
`advisory-scan.yml` workflow audits `main` daily and on lockfile pushes, and
keeps one open `Dependency advisories` issue per lockfile for whatever it
finds. No advisory is ignored anywhere; a known one with no fix stays in that
issue until a fix ships.

Each `pre-push` job runs through
[`hook-guard.sh`](.github/scripts/hook-guard.sh), which asks
[`changes.sh`](.github/scripts/changes.sh) whether that job's CI group
changed since `origin/main`. A hook and its CI job therefore run on the
same files, and a path added to `changes.sh` reaches both. To add a hook,
name its CI group as the guard's first argument; an unknown group fails the
hook instead of skipping it.

Grammar and spelling checks run through
[`scripts/lint-mechanics.sh`](scripts/lint-mechanics.sh), which the hook and CI
both call. In CI, it checks every document on the list. In `pre-push`, it checks
only the Markdown in your push, and all of it when `.ltex.json` or the script
changed, so a push with no prose never starts the JVM. The image is pinned by
digest in the script.

Vale runs through [`scripts/lint-prose.sh`](scripts/lint-prose.sh), which the
hooks and CI both call. It runs the
official `jdkato/vale` image, pinned by tag and digest in the script, so
bumping Vale is one edit. CI calls the same script, so Docker is the only
thing a machine needs.

No hook reaches for a linter CI doesn't also run.

## Commit messages

[Conventional Commits](https://www.conventionalcommits.org/):
`type(scope): short description`, subject under 50 characters, lowercase,
no trailing period. Types: `feat`, `fix`, `docs`, `style`, `refactor`,
`perf`, `test`, `build`, `ci`, `chore`, `revert`. A breaking change gets a
`BREAKING CHANGE:` footer — [release-please](https://github.com/googleapis/release-please)
reads these to compute the next version.

## Workflow

- Everything lands through a pull request — branch, push, open a PR against
  `main`.
- Spec-first for any new HTTP endpoint: [`openapi/openapi.yaml`](openapi/openapi.yaml)
  gets the addition, reviewed on its own, before the handler.
- CI has to be green before a PR merges. The required checks on `main` are
  `build, vet, test`, `golangci-lint`, `redocly-lint`, `frontend`, `e2e`,
  `docker build`, `markdown format (prettier)`,
  `markdown structure (markdownlint)`, `prose mechanics (ltex)` and `changes`.
  A branch also has to contain the latest `main`. The other jobs depend on
  `changes` and count as passed when they're skipped, so it has to be required
  for its own failure to block a merge.
- The project's current capabilities are specced under
  [`openspec/specs/`](openspec/specs/); a new one goes through
  [OpenSpec](https://github.com/Fission-AI/OpenSpec)'s
  `openspec/changes/` proposal flow before it's implemented.

## Dependabot merges

Dependabot pull requests arm auto-merge themselves, under `RELEASE_TOKEN`. A
merge made with the default `GITHUB_TOKEN` starts no workflows, so `main` would
get no CI run and a `fix:` bump no release. A run that Dependabot triggers can't
read Actions secrets, so the repository holds `RELEASE_TOKEN` twice: under
Settings → Secrets and variables → Actions, and again under Dependabot. Rotate
both together.

`.github/scripts/auto-merge-token.test.sh` runs in the `changes` job. It fails
when a `*auto-merge.yml` workflow has no `gh pr merge` or `gh api …/merge` step
it recognizes, or when such a step doesn't set `GH_TOKEN` to `RELEASE_TOKEN`. It
reads text, not YAML, so it guards against the usual slip and proves nothing
more.

## Releases

[release-please](https://github.com/googleapis/release-please) computes the
next version from Conventional Commits on `main` and keeps a release pull
request open; merging it tags the release, and
[goreleaser](https://goreleaser.com) cross-compiles the binaries and builds
the multi-arch Docker image. Nobody picks a version by hand.

The release pull request also moves `info.version` in `openapi/openapi.yaml`, the
lines between its `x-release-please` comments, so the API reports the version of
the binary that serves it. `scripts/check-openapi-version.sh` fails the pull
request when that version and `.release-please-manifest.json` disagree.

The release workflow's `screenshots` job then recaptures the screenshots in
the README against the new build and opens a PR with the diff for review.
There is one image per page under `web/src/routes/`, except `/releases` and
`/legal` (the pages the footer links to), captured from mocked data by
`web/scripts/capture-screenshots.mjs`. The screenshot section of the README,
between the `<!-- screenshots:start -->` and `<!-- screenshots:end -->`
markers, is generated from `web/scripts/screenshot-routes.ts` and is not edited
by hand.
A new page needs an entry there and a capture in the script: a unit test fails
until it has both, and `bun scripts/update-readme-screenshots.ts` (which
`web/scripts/capture-screenshots.sh` runs) rewrites the section.
That step needs the repo's Settings → Actions → General → "Allow GitHub
Actions to create and approve pull requests" enabled -- GitHub's default
`GITHUB_TOKEN` can't open a PR without it, and the job fails silently on
`gh pr create` otherwise.

## Which CI checks run

`ci.yml` runs a check only when files it covers change. Its first job,
`changes`, turns the changed files into one flag per kind of check, using the
paths in `.github/scripts/changes.sh`, and every other job runs on its flag.
A skipped job counts as a pass for the required checks. Editing `ci.yml` or
the script runs everything.

When a job starts reading a new kind of file, widen its group in
`changes.sh` and add a case to `.github/scripts/changes.test.sh` first. The
test runs in the `changes` job, so a missing path fails CI instead of
skipping a check that should have run. Run it locally with
`.github/scripts/changes.test.sh`.
