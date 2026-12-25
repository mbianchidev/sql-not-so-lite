# Installation and releases

[Documentation index](README.md) | [Installation guide](installation.md) | [Developer guide](development.md)

## Release contents

The configured `vMAJOR.MINOR.PATCH` release workflow publishes the following
artifacts, available starting with `v0.0.3`. The older `v0.0.1` and `v0.0.2`
releases are source-only; check
[actual release assets](https://github.com/synctune-open/sql-not-so-lite/releases)
before using package, archive, or published-image instructions.

| Platform | Architectures | Artifacts |
|----------|---------------|-----------|
| macOS | AMD64, ARM64 | `sql-not-so-lite_VERSION_darwin_ARCH.tar.gz` |
| Linux | AMD64, ARM64 | `sql-not-so-lite_VERSION_linux_ARCH.tar.gz`, `.deb`, `.rpm` |

Every binary contains the built web GUI and a release version shared by
`sqnsl version`, the HTTP health endpoint, and gRPC `Ping`. The archives also
contain the README and MIT license. `checksums.txt` covers all eight artifacts, and
`checksums.txt.sigstore.json` is its signature.

Homebrew publication is managed separately in
[mbianchidev/homebrew-tap](https://github.com/mbianchidev/homebrew-tap). The formula
selects a verified archive for the current OS and architecture; this repository's
release workflow does not write to the tap. The
[pending central updater](#central-homebrew-publication) will publish stable
formula updates after artifact verification and native tap CI,
normally within an hour of published artifacts once enabled. Prereleases publish
versioned artifacts and container images, but do not change the formula or the
container's `latest` tag.

## Portable archives

Download the archive for your OS and architecture and `checksums.txt` from the
same release. For example:

```bash
VERSION=0.0.3
ARCHIVE="sql-not-so-lite_${VERSION}_darwin_arm64.tar.gz"
gh release download "v$VERSION" --repo synctune-open/sql-not-so-lite \
  --pattern "$ARCHIVE" --pattern checksums.txt
grep "  $ARCHIVE$" checksums.txt | shasum -a 256 -c -
tar -xzf "$ARCHIVE"
mkdir -p "$HOME/.local/bin"
install -m 755 sqnsl "$HOME/.local/bin/sqnsl"
sqnsl version
```

Add `$HOME/.local/bin` to `PATH`. On Linux,
`sha256sum -c` can be used instead of `shasum -a 256 -c`.

## Services and upgrades

Homebrew users should manage the daemon with `brew services start`, `stop`, or
`restart mbianchidev/tap/sql-not-so-lite`. Run this as your normal user, not with
`sudo`. Do not also run `sqnsl install`, which would create a second service.

Debian and RPM packages install `/usr/bin/sqnsl` and the user unit
`/usr/lib/systemd/user/sqnsl.service`. They do not enable a system-wide service
or start the daemon during installation. Enable it as your normal user:

```bash
systemctl --user daemon-reload
systemctl --user enable --now sqnsl
```

Installed releases update themselves; see [automatic updates](updates.md). After
upgrading a package by hand, a running daemon restarts itself within a minute
unless automatic updates are off. Package removal removes
the executable and packaged unit, but does not remove `~/.sql-not-so-lite` or
any databases. Stop/disable the service before removing the package:

```bash
systemctl --user disable --now sqnsl
```

For archive/source installations, `sqnsl install` uses the installed binary's
actual path. The normal per-user configuration and data paths remain unchanged.

## Containers

The GHCR image supports `linux/amd64` and `linux/arm64`. Stable tags include
the version without `v` (for example, `:0.0.3`) and `:latest`.

```bash
export SQNSL_AUTH_TOKEN="$(openssl rand -hex 32)"
docker run --rm \
  -p 127.0.0.1:9147:9147 -p 127.0.0.1:50051:50051 \
  -v sqnsl-data:/data \
  -v "$HOME/example-databases:/scan:ro" \
  -e SQNSL_SCAN_ROOT=/scan \
  -e SQNSL_AUTH_TOKEN -e SQNSL_BIND_ADDRESS=0.0.0.0 \
  ghcr.io/synctune-open/sql-not-so-lite:0.1.1
```

Images up to `0.1.1` are also at the old address, `ghcr.io/mbianchidev/sql-not-so-lite`.
Later releases publish only to `ghcr.io/synctune-open/sql-not-so-lite`.

The native binary is preferable for full desktop discovery. Containers only
see mounted paths. Read-only source mounts support discovery, inspection, and
replication, but in-place restore requires a writable mount.

`HOME=/data` keeps configuration, PID files, logs, replicas, and snapshots in
the persistent volume. Managed databases and the catalog also use `/data`.
The default scan root is `/data`; override `SQNSL_SCAN_ROOT` for source mounts.
An image upgrade must reuse the same data volume.

Container listeners bind internally on all interfaces so published ports work, and require the admin token. The examples publish only on host loopback. Sign in to the GUI with that token; use a TLS-terminating proxy for remote access.

These authentication defaults apply to builds containing the CRUD API feature. Earlier release images may retain their original listener/authentication behavior; use the documentation matching the installed version.

The release Dockerfile copies the already verified GoReleaser binaries. Its
only build-time command runs on the builder's native architecture, so creating
the multiarch image does not require installing QEMU on the host.

## CI policy and reuse

Draft pull requests run Go tests/build, mocked release/formula tests, and frontend
installation, lint, build, and mocked browser workflows.
Marking a PR ready runs the full packaging and native-platform matrix; subsequent
pushes to a ready PR also run the full suite. Returning to draft restores the
lightweight checks. Superseded PR runs are canceled, but release runs are not.
`CI result` rejects failed/canceled prerequisites and only accepts intentionally
skipped distribution checks for drafts.

Mocked release/formula tests run independently of Go and frontend checks. Snapshot
packaging can start as soon as the Go and frontend jobs pass, without waiting for
those tests. `CI result` still requires the release tests on every run, and release
publication waits for the complete CI workflow, including all native checks.
This shortens the packaging dependency chain at the cost of one additional
Ubuntu job's checkout and Node.js setup.

The release tests also exercise GUI verification with synthetic archives and a
mock daemon. GUI smoke checks require the entry module and HTML-linked JavaScript
bundles to return successful responses, JavaScript content types, and nonempty
content. A small import-only entry module is valid; there is no minimum bundle
size.

Package-test containers run without network access. CI installs unsigned snapshot
RPMs with a per-command `--nosignature` exception.
RPM digest validation, release-artifact checksums, and installed-binary equality
checks remain enabled; the container's system-wide RPM policy is not changed.

The frontend is built once per workflow revision and passed as a SHA-named
artifact to snapshot packaging and release publication. Consumers download it
outside the checkout, then the shared GUI build hook stages it after GoReleaser's
clean-Git validation. This preserves release validation without rebuilding the
frontend or making the checkout dirty before validation. Local builds use the
same hook to install locked frontend dependencies and build from source.
Production binaries are rebuilt with the stable version rather than publishing
snapshot-versioned binaries.

Cross-compilation uses a separate Go setup-cache fingerprint from the native
Go job, so a native-only cache cannot prevent the cross-target cache from being
saved. Homebrew bundles are cached by runner, architecture, Ruby runtime, and
Gemfile lock hash; installation/style/tests still run on both Mac architectures.
Caches only accelerate recomputation and are not substitutes for successful tests.

Hosted Mac jobs move the unrelated preinstalled `aws/tap` and `hashicorp/tap`
checkouts to runner temporary storage before Homebrew's developer tooling loads
formulae. This avoids stale SAM CLI and Vagrant imports without uninstalling
runner tools or filtering diagnostics. The local Homebrew test helper does not
alter unrelated taps.

Go compilation/test worker counts are bounded using the Linux runner's available
CPU and memory. Target builds run at most two at a time without multiplying
per-target package parallelism. PR matrices fail fast; release matrices collect
all platform results. Docker builds retain their no-cache policy.

Generic Linux jobs use `ubuntu-latest`, and native ARM Mac checks use
`macos-latest`. Native Linux ARM64 and Intel Mac checks retain
`ubuntu-24.04-arm` and `macos-15-intel`: GitHub currently offers no floating
alias for either architecture. Replacing these with the generic latest labels
would lose native architecture coverage. See the
[hosted-runner label reference](https://docs.github.com/en/actions/reference/runners/github-hosted-runners).

## Publishing

The `Release` workflow runs on `v*` tags. Before publishing it runs the same CI
as a pull request, including cross-platform archive execution, GUI/API checks,
and Debian/RPM installation/removal on AMD64 and ARM64. It then requires the
tagged commit to be reachable from `main` and the original tag to still exist
at the expected object. A removed/replaced tag must not be revived by rerunning
an old workflow.

A read-only preflight validates the live tag, its ancestry from `main`, and
whether stable-release tap credentials are configured before starting the full
CI matrix. It receives only a credential-presence boolean, not the deploy key.
Publication repeats these checks after CI to catch a tag removed or replaced
during testing.
Invalid releases therefore avoid expensive packaging and native checks, while
valid releases pay for one additional Ubuntu checkout/job startup. This does not
reduce macOS runner queue time. The two publication job names and their skipped
status on preflight failure remain compatible with automated rollback.

After changes have been reviewed and merged, use a clean checkout and a new
stable version. The script switches to `main` and pulls `origin/main` before
release checks:

```bash
./release.sh 0.0.3  # v0.0.3 is equivalent
```

This is a real publication command, not a dry run. `./release.sh --help` is
safe and prints usage. The executable shell entry point delegates to
`scripts/release.mjs`, using the same Node.js runtime as the other release tools.

### Prerequisites and version bump

Requires Git, Node.js 22+, and a recent GitHub CLI (`gh`). Use Node.js **26.12.1**,
pinned in [`.node-version`](../.node-version), to match CI and the release tools. The
operator needs source-repository push access, Actions write access for
cancellation, read access to the tap, and GHCR `read:packages` access. Git
authentication and a Git committer identity must already work.

The script first uses the existing `gh` credentials. If login is missing or a
preflight API returns HTTP 401/403, an interactive terminal prompts for a
**hidden, one-off token**. Supply a classic personal access token with `repo`
and `read:packages` access. The script retries the entire GitHub preflight once
with that token, checking repository permissions and publication state again.
An invalid or insufficient token fails before creating a tag; it never falls
back to an empty registry.

The prompted token stays in process memory and overrides `GH_TOKEN` and
`GITHUB_TOKEN` only for this invocation's `gh` subprocesses, including rollback.
It is not echoed or included in command arguments, Git config, recovery journals,
or saved `gh` authentication. The script never runs `gh auth login` or
`gh auth refresh`, changes the parent shell environment, or passes this token
to Git. It does not install tools or change Git config. "One-off" describes
the script's use, not GitHub token validity: the script does not create or
revoke the token, whose configured expiry still applies.

Blank input, invalid whitespace, EOF, Ctrl-C, or the command timeout stops
token entry without tagging. Noninteractive runs cannot prompt and fail
explicitly; supply an already-authorized `GH_TOKEN` before starting unattended
publication. No further token prompts occur after the initial preflight.

The package inventory is required even before the first packaged release.
Listing accessible packages successfully distinguishes an absent package
from a package hidden by insufficient permissions. An authorization/network
failure is not treated as an empty registry.

`make test-release` exercises authentication with synthetic tokens and real
pseudo-terminals. These tests additionally require Python 3.9+ and its
standard-library `pty` module on macOS or Linux. Running a release does not
require Python.

Before changing branches, the script requires a clean checkout, validates that
`origin` and any explicit push URL refer to this repository, rejects active Git
operations, and acquires the shared release lock. It then switches to `main`
and pulls explicitly from `origin/main` using fast-forward-only updates,
regardless of local pull/rebase/autostash settings. This happens before GitHub
authentication, version inventory, or tag creation.

Unpushed local `main` commits, divergent history, or a failed pull stop the
release without creating a tag. Local work is never stashed, reset, rebased,
or merged into a release. If `main` is already checked out in another worktree,
run the script from that worktree instead. Other branches remain untouched.
The script leaves `main` checked out and does not undo its fast-forward update
after later failures or release rollback. `HEAD` must still equal the advertised
`origin/main` commit immediately before tagging.

Product versions are canonical `vMAJOR.MINOR.PATCH` Git tags. GoReleaser strips
the `v` and injects the version into `server.Version` for the CLI, HTTP, and
gRPC. The script creates an unsigned annotated tag containing a unique
invocation ID and pushes only that tag. No version file or bump commit is
needed; `web/package.json` remains the private frontend package's `0.0.0`.

Both `X.Y.Z` and `vX.Y.Z` are accepted. Leading zeroes, prerelease/build suffixes,
whitespace, and extra arguments are rejected. Numeric components are compared
without floating-point truncation. The version must advance beyond existing
stable Git tags, GitHub releases (including drafts), and GHCR tags. Existing
target archives/images, partial architecture images, and local/remote tags are
conflicts, never overwritten.

A failed version is reusable when all its previous Release runs completed
with `failure`, `cancelled`, or `timed_out` on their first attempt, and the source
publication job was skipped, along with the retired Homebrew job if present in
a historical run. The script verifies each run's identity and attempt-specific
jobs, rechecks its live state, and requires no target release/image or
local/remote tag to remain. Active, successful, rerun, previously publishing,
or unverifiable historical runs still block reuse.
There is no need to delete old workflow runs to retry a pre-publication failure.

The script inventories publication state again immediately before creating the
tag and checks that the verified history has not changed. After pushing, it
discovers the source repository's new `Release` workflow run by its workflow
ID, tag, commit SHA, push event, and first run attempt. Verified historical run
IDs are excluded even when they share the current commit; the script never
watches or cancels an old run as the new invocation's run. A changed/rerun
historical run, a rerun of the new run, or multiple new matching runs makes
ownership uncertain and stops automatic cleanup. Successful completion also
requires the expected nonempty release assets and canonical GHCR version tag
to be visible. It neither queries the tap nor waits for an independently
verified Homebrew update.

### Connection problems

A dropped connection to GitHub does not stop a release. The script repeats reads, the
tag push, and the rollback steps, and prints each retry. All of them are safe to repeat.
Before the tag is pushed it retries for up to the command timeout; afterwards for as
long as the release or rollback timeout allows. Denied requests are never repeated.

### Rollback and recovery

`SIGINT`, `SIGTERM`, timeouts, and failures enter the same bounded cleanup path.
Before deleting a pushed tag, the script identifies its owned run, requests
cancellation if needed, and waits for terminal state. It then verifies that
the source publication job and any recorded legacy Homebrew job were skipped
and that no target release/image has appeared. Only then does it compare-and-delete
its own remote tag using an exact-object lease and delete the local tag using
Git's expected-old-object check. These operations never rewrite a branch or
delete another writer's tag.

Once source publication has started, rollback is **not
automatically complete**. GitHub assets may already be downloaded; GHCR version
and architecture images or `latest` may already exist; an independent tap update
may have consumed published archives. Blind deletion/reversion would risk
consumers and concurrent releases. The script preserves these resources and
the tag, exits `2`, and
prints the exact run and recovery journal. It also exits `2` if cancellation,
ownership, API visibility, registration, or cleanup cannot be confirmed.

Recovery journals are stored in the common Git directory under
`sqnsl-releases/vVERSION-INVOCATION.json`. They record the target commit/tag
object, invocation/run identity, verified historical run IDs/commits/publication
jobs, cleanup progress, and prior/current release and GHCR image IDs/digests/tags
(including `latest`). Tap state is no longer inventoried by the source release
script.
They contain no tokens and are not committed. A lock in `sqnsl-release.lock`
serializes local invocations across worktrees.

Do not manually retag, rerun workflows, or edit publication resources while
the script is active. After incomplete recovery, first inspect the recorded
run and confirm publication has stopped. Compare the journal with current
remote state, then choose whether to complete the release or explicitly
restore/remove only invocation-owned resources with suitable permissions.
The script deliberately does not delete GitHub releases or GHCR versions,
reset shared `latest`, or revert/force-push the tap. Those post-publication
actions require an operator's recovery policy, package/tap write access, and
checks for subsequent releases. Independent tap-repository CI is not part of
the source repository's Release run.

`SIGKILL`, a power loss, or a lost machine cannot run cleanup. Inspect the
journal, remote refs, and exact workflow before recovery. A stale lock is
never removed automatically; remove it only after confirming no owner process
is still running. After a confirmed clean pre-publication rollback, rerun
`./release.sh vVERSION` from a clean checkout to retry the same version.
The script updates `main` again, then creates a new tag invocation and workflow
run; do not manually retag or rerun the old workflow. The script revalidates history and
publication state before allowing reuse. If somebody ran
`go install` for a tag before it was rolled back, Go's public module cache keeps that
commit forever: retry the version only from the same commit, or choose a new version.
Previously published or uncertain
versions still require a new version or explicit coordinated recovery.

| Exit | Meaning |
|------|---------|
| `0` | Release workflow and publication verification succeeded |
| `1` | Preflight failed, or failure was fully rolled back before publication |
| `2` | Recovery/cleanup is incomplete or ownership is uncertain |
| `64` | Invalid version or CLI arguments |
| `129`, `130`, `143` | SIGHUP, SIGINT, or SIGTERM with no remaining owned resources |

Waits are bounded and configurable in seconds (positive decimal values, at
most one day):

| Environment variable | Default | Scope |
|----------------------|---------|-------|
| `SQNSL_RELEASE_TIMEOUT_SECONDS` | `7200` | Workflow/publication monitoring after tag push |
| `SQNSL_RELEASE_ROLLBACK_TIMEOUT_SECONDS` | `300` | Entire rollback attempt |
| `SQNSL_RELEASE_COMMAND_TIMEOUT_SECONDS` | `60` | Each Git/gh subprocess (capped by an active deadline) and one-off token entry |
| `SQNSL_RELEASE_POLL_SECONDS` | `10` | Maximum delay between polls |

Initial workflow registration is additionally bounded to three minutes.
The pre-existing `v0.0.1` and `v0.0.2` source-only releases are never modified.

### Publication credentials

The repository's `GITHUB_TOKEN` publishes release assets and GHCR images with
`contents: write` and `packages: write`. Source releases need no tap-write secret
or cross-repository credential. The planned tap updater will read public stable
releases using credentials managed in the tap repository.

GitHub initially makes a newly published container package private, even for a
public source repository. After the first successful release, change the
`sql-not-so-lite` container package's visibility to **Public** in GitHub package
settings to allow anonymous pulls. This is a one-time GitHub setting, not a
container build option.

### Release signature

The publish job signs `checksums.txt` with [Cosign](https://docs.sigstore.dev/)
and the workflow's own GitHub identity (`id-token: write`). There is no signing key
to store or rotate. Installed releases accept a new version only when that identity is
exactly this repository's `.github/workflows/release.yml` running for the
version's tag. To check a release by hand:

```bash
cosign verify-blob checksums.txt --bundle checksums.txt.sigstore.json \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-identity "https://github.com/synctune-open/sql-not-so-lite/.github/workflows/release.yml@refs/tags/v$VERSION"
```

**Renaming or moving the repository or `release.yml` breaks automatic updates for
every installed release.** First ship a release that accepts both identities.
Releases must also keep the start-check contract in
[`internal/update/trial.go`](../internal/update/trial.go), or older versions
refuse them.

### Central Homebrew publication

Central tap automation is being introduced separately and is not enabled by
this source-repository change. Once enabled, it will check all included projects'
public stable releases hourly, verify each supported archive's actual bytes
against GitHub's SHA-256 and published `checksums.txt`, and open one verified
batch update PR. The complete native tap CI must pass before a separate trusted
default-branch workflow auto-merges eligible release-only bot updates, subject
to review guards. Updates should normally appear within an hour of published
artifacts. The automation implementation PRs remain drafts for human review.

If an update is delayed or blocked, inspect the central updater's PR and CI in
the tap repository. Until that automation is enabled, coordinate formula updates
there; rerunning this repository's release workflow does not update Homebrew.
Do not republish or retag a valid source release to repair a tap update.

The tap uses a formula so the daemon works with `brew services`; GoReleaser's
deprecated `brews` integration is not used. The local formula generator remains
only for snapshot installation tests, including checksum and architecture checks.

## Local verification

With Go, the pinned Node.js **26.12.1**, GoReleaser 2.18.3, and a running Docker/Buildx environment:

```bash
make test-release
goreleaser check
make release-snapshot
```

Snapshot builds publish nothing. They produce all archives/packages, build
separate local container images for both Linux architectures, verify checksums,
run the native binary and container against isolated fixture directories, and
install/remove native-architecture Debian and RPM packages in disposable
containers. All runtime tests use temporary data, not the user's databases.

`make test-release` needs only Node.js, Bash, and Git. It uses disposable
checkouts/bare remotes and a strict mocked `gh` executable, never live release
resources. It covers normalization, monotonic bumps, conflicts, exact run
selection, cancellation and timeout behavior, partial publication, cleanup
failures, and concurrent tag ownership. The shared workflow tag gate is tested
against local remotes, including replacement tag objects pointing to the same
commit. These tests run in the release-automation CI job on drafts as well as
the full ready/tag suite.

On a Mac without an existing Homebrew installation of sql-not-so-lite, run
`bash scripts/test-homebrew.sh dist` to install/test/remove the generated formula
against local snapshot archives in a temporary tap. CI runs this on both Mac
architectures. The check does not start a Homebrew service or change the public
tap.
