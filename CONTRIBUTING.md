# Contributing to Bast

Thanks for helping improve Bast. Keep changes focused, preserve native OpenSSH behavior, and avoid introducing a second configuration format for hosts or keys.

By submitting a contribution, you agree that it is licensed under the [Bast Source License](LICENSE).

Questions and discussion: [discord.gg/bast](https://discord.gg/bast).

## Development

You need Go 1.26, Bun 1.3+, and the native `ssh`, `ssh-keygen`, and `ssh-add` commands.

```sh
bun install
bun run check
```

Run the web development server with `bun run dev`. Build the CLI alone with `bun run build:bast`.

Run `gofmt` on changed Go files before opening a pull request. This repo ships a pre-commit hook that auto-formats staged `.go` files:

```sh
git config core.hooksPath .githooks
```

CI still enforces `test -z "$(gofmt -l .)"` within `apps/bast`. Include tests for behavior changes, especially changes that write SSH configuration or private-key files.

## Project layout

- `apps/bast`: Go CLI and terminal interface
- `apps/bast/internal`: CLI, TUI, OpenSSH, metadata, cloud, telemetry, and updater packages
- `apps/web`: Next.js site, documentation, installer scripts, telemetry, and error-reporting routes
- `skills/bast`: Canonical agent skill (`SKILL.md`) for `npx skills add ellipse-software/bast`

After editing `skills/bast/SKILL.md`, run `bun run sync:skill` so `apps/web/public/bast.skill.md` and its checksum stay in sync (also run by `bun run check`).

Never include real hostnames, private keys, fingerprints, or production SSH configuration in issues, fixtures, screenshots, or pull requests.

## Release channels

Every CLI change pushed to `master` publishes a rolling nightly pre-release via `.github/workflows/nightly.yml`. Tagged releases (`v*`) are stable and use `.github/workflows/release.yml` instead.

Nightly builds use version strings like `nightly.YYYYMMDD.<sha>`, update the rolling GitHub release tagged `nightly`, and bump the `bast-nightly` Homebrew formula in `ellipse-software/homebrew-tap`. Both formulae compile from source: the tagged GitHub archive for `bast`, and the nightly commit for `bast-nightly`. The Bast Source License is source-available and is not an OSI-approved open source license, so `Formula/bast.rb` is not a candidate for `homebrew/core`. Install from the tap with `brew install ellipse-software/tap/bast`.

Stable tags also build `.deb`, `.rpm`, `.apk`, and Arch packages and publish them to the signed repository at `https://packages.bast.sh`. Nightly is script and Homebrew only. Publishing the repo requires `LINUX_SIGNING_PRIVATE_KEY`, `LINUX_SIGNING_PUBLIC_KEY`, `PACKAGES_R2_ACCOUNT_ID`, `PACKAGES_R2_ACCESS_KEY_ID`, and `PACKAGES_R2_SECRET_ACCESS_KEY` (optional `LINUX_SIGNING_PASSPHRASE`, `LINUX_APK_RSA_*`, `PACKAGES_R2_BUCKET`).

Stable and nightly installs are mutually exclusive at the same path. Script installs use separate receipts (`https://bast.sh/install` vs `https://bast.sh/install-nightly`); running either installer uninstalls the other channel first (including a Homebrew install of the other formula). The Homebrew formulae also declare `conflicts_with` each other.

Try nightly builds with:

```sh
curl -fsSL https://bast.sh/install-nightly | sh
# or
brew install ellipse-software/tap/bast-nightly
```

## Changelog

User-facing product changes (CLI, installers, updater, and behavior) add a bullet under `Unreleased` in `CHANGELOG.md` in the same change. Website-only work does not.

`bash .github/scripts/changelog.sh preview` prints commits since the last stable tag next to the current Unreleased notes.

## Stable release

1. Review notes: `bash .github/scripts/changelog.sh preview`
2. Cut the version: `bash .github/scripts/changelog.sh cut vX.Y.Z`
3. Commit `chore: release vX.Y.Z` and push to `master`
4. Tag and push `vX.Y.Z`

The tag workflow publishes the GitHub release body from that changelog section. Publishing fails if the section is missing or empty. Nightly notes are unchanged.

Stable tags also post that changelog section to Discord as an embed. Prerelease tags and nightlies are not posted. A rerun does not post again when the GitHub release is already published. If the Discord post fails, rerun the failed announce job after the release job has published.

Set the repository Actions secret `DISCORD_RELEASES_WEBHOOK_URL` to an incoming webhook for the releases channel. The announce job fails if the secret is missing or Discord rejects the post. That failure leaves the GitHub release in place.

### WinGet submissions

After publishing a stable GitHub release, `release.yml` calls `winget.yml` to submit its attached `EllipseSoftware.Bast` manifests to [microsoft/winget-pkgs](https://github.com/microsoft/winget-pkgs). Both Windows architectures use the signed release archives. Nightly and prerelease tags are excluded. Submission opens a pull request; availability in WinGet depends on Microsoft's validation and review.

Set the repository Actions secret `WINGET_TOKEN` to a classic GitHub personal access token with `public_repo` and `workflow` scopes. WinGet Create syncs the account's `winget-pkgs` fork before submitting; `workflow` is needed when upstream commits change files under `.github/workflows`. Without it, manifest validation can succeed but fork syncing fails. Use a maintainer or release account that can fork and submit to `microsoft/winget-pkgs`, and complete Microsoft's CLA if requested. The default `GITHUB_TOKEN` cannot submit to another repository. See [WinGet Create token setup](https://github.com/microsoft/winget-create/blob/main/doc/token.md) and [GitHub's scope reference](https://docs.github.com/en/apps/oauth-apps/building-oauth-apps/scopes-for-oauth-apps). The token is passed through the environment, never a command-line argument. Missing or expired credentials fail the submission job without undoing the published GitHub release.

If submission reports that the fork could not be synced, check the PAT's `workflow` scope and inspect the fork on GitHub. A manual sync with `gh repo sync OWNER/winget-pkgs --source microsoft/winget-pkgs --branch master` exposes GitHub's underlying error (the local CLI credential also needs the required scope). Do not force-sync a diverged fork. After correcting the token scopes, rerun the failed job; replace the `WINGET_TOKEN` secret only if you generated a new token.

To submit an existing release or retry independently of the build, run **Submit to WinGet** from the Actions tab with its `vX.Y.Z` tag, or:

```sh
gh workflow run winget.yml -f tag=vX.Y.Z
```

The workflow skips versions already merged or with an open submission. If Microsoft closes a submission without merging it, address the reported problem before retrying. It downloads the manifests attached to that release, so changes to the templates alone do not change a retry's contents. WinGet Create is pinned by version and SHA-256 in `winget.yml`; update both together when upgrading it.
