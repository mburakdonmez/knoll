# Releasing Knoll

The workflow `release` (`.github/workflows/release.yml`) builds a release on GitHub-hosted runners. It builds every file, publishes the GitHub release, pushes the server images to GHCR and updates the Homebrew tap. `scripts/release.sh` on a Mac does the same without GitHub Actions: see [Release on a Mac](#release-on-a-mac). Both use the same scripts, so the file names and the layout of `SHA256SUMS` are the same.

## Make a release

1. Add a section `## [x.y.z] - YYYY-MM-DD` to `CHANGELOG.md`. Its text becomes the release notes.
2. Commit, and push `main`.
3. Start a dry run: `gh workflow run release -R mburakdonmez/knoll -f version=x.y.z`. It builds and checks every file into workflow artifacts. It publishes nothing and uses no secret. For a branch, add `--ref <branch>`. To build the den images also when `images-<imgver>` is complete, add `-f build_images=true`.
4. Start the release: `gh workflow run release -R mburakdonmez/knoll -f version=x.y.z -f dry_run=false`. The release runs the job `dry-run` first. The job `release` starts, and asks for the approval, only after `dry-run` passes.
5. When the builds passed, the job `release` waits for the approval of the environment `release`. Open the run, select **Review deployments**, then **Approve and deploy**.
6. Open the release page and make sure that it shows every file in [Release files](#release-files).

See [Release times](#release-times) for the time of each job.

### The workflow

| Job | Runner | What it does |
|---|---|---|
| `prepare` | ubuntu-24.04 | `scripts/release.sh --preflight x.y.z`: the checks that stop a release (release identity, identity guard, `main`, the tag, the `CHANGELOG.md` notes, a published release) and the images decision. A release runs on `main` only. |
| `checks` | ubuntu-24.04, windows-2025, and the runners of the installer tests | The workflow `ci`: `make lint` (`go vet`, `gofmt`, the UI type check and lint, `actionlint`), `shellcheck -x`, the UI tests, `go test ./...`, the Windows desktop tests, and the [installer tests](#installer-tests) with the newest published release |
| `ui` | ubuntu-24.04 | Builds the UI one time. Each build job uses this build. |
| `cli` | ubuntu-24.04 | `scripts/dist-cli.sh`: the 6 CLI archives |
| `install-test` | ubuntu-24.04, ubuntu-24.04-arm, macos-15, windows-2025 | The [installer tests](#installer-tests) with the new CLI archives of the job `cli`. The jobs `release` and `dry-run` need it: a release cannot publish when an installer script fails. |
| `macos` | macos-15 (Apple silicon) | `scripts/package-macos.sh`: the universal app (`lipo` of arm64 and x86_64) as `.dmg` and `.zip`. It makes sure that the app and the bundled CLI have both CPUs. |
| `windows` | windows-2025 | `scripts/package-windows.sh` in the MSYS2 bash, with `zip` and NSIS from MSYS2. It runs `knoll.exe --version` from the `.zip`. |
| `linux` | ubuntu-24.04 | `scripts/package-linux-container.sh`: the `.deb` and the AppImage in the Ubuntu 22.04 container, in the Docker engine of the runner |
| `images` | ubuntu-24.04 (amd64), ubuntu-24.04-arm (arm64) | Only when `images-<imgver>` is not complete: `scripts/build-images.sh` builds the 2 images of the CPU of the runner, natively, and runs the smoke test in the Docker engine of the runner |
| `release` | ubuntu-24.04, environment `release` | `scripts/release.sh x.y.z` with the files of the build jobs in `dist/x.y.z/`, so it builds nothing (see below). Then it checks the signatures of the tags. |
| `dry-run` | ubuntu-24.04 | In every run. First, `scripts/release-jobs.sh` makes sure that each job of the run passed (see [When a job fails](#when-a-job-fails)). Then: `scripts/release.sh --skip-upload x.y.z` with a throwaway signing key, the manifest and the signature of the images, the GHCR images into a local registry, and the tap files. In a release, the job `release` waits for it, so a job that did not run, a broken GHCR build or a broken tap file stops the release before the approval request. The artifact `dry-run-result` has `SHA256SUMS`, its signature and the tap files. |

The job `release` runs the [steps of release.sh](#the-steps-of-releasesh): it makes or updates the draft, uploads each file, checks the CLI archives, signs `SHA256SUMS`, publishes `images-<imgver>` when the images were built, makes the signed tag `vx.y.z` on `HEAD` and pushes it, makes sure that each file on the draft has the size and the SHA-256 of `SHA256SUMS`, publishes the release, pushes the GHCR images and pushes the signed tap commit.

### When a job fails

A failure before the publish leaves only a draft. Nobody but the repository members sees a draft. Correct the cause, then do one of these:

- Select **Re-run failed jobs** in the run. The jobs that passed keep their artifacts. The job `release` uploads only the files that the draft does not have with the same SHA-256.
- Start a new run with the same version. It builds every file again and replaces the files of the draft that changed.

A job that gets no runner also stops the release. GitHub shows it as cancelled, with no steps and the text "The job was not acquired by Runner of type hosted even after multiple attempts". Select **Re-run failed jobs** in the run: GitHub starts this job and the jobs after it again.

Two controls come before the approval request:

- The conditions of the jobs `dry-run` and `release` name each job of their `needs`, and accept only the result `success`. The job `images` can also be skipped, but only when `prepare` decided to reuse the images. For a job that starts after `dry-run`, this is the only control.
- The first step of `dry-run`, `scripts/release-jobs.sh`, reads each job of this attempt from the GitHub API. The result of a matrix or of the workflow `ci` is one value for many jobs, so it can hide a job that did not run. The step stops when a job has another conclusion than `success`, or when a job of its list is missing. The only exceptions are the same skipped job `images`, and the jobs `dry-run` and `release`. When the API gives an error, a short list or a job that is not completed, the step reads the list again for 50 seconds. Then it stops, and its log names each job and what to do.

When you add, rename or remove a job or a matrix value in `release.yml` or `ci.yml`, change the list in `scripts/release-jobs.sh`. For a job of `release.yml`, also change `needs` and `if` of `dry-run` and `release`. `TestReleaseWorkflow` in `scripts/` compares the two workflow files with the list and fails when they do not agree.

When the job `release` fails after the publish (for example at GHCR or at the tap), select **Re-run failed jobs**. The release has the same files as the artifacts. The job takes `SHA256SUMS` and `SHA256SUMS.sig` from the release and signs nothing, so it continues with GHCR and the tap. A new run stops in `prepare`, because a published release cannot get new files (see [A published release](#a-published-release)).

### Security

- Only a user with write access can start a workflow by hand. The workflows run on a push to `main`, on a pull request, and by hand. No workflow uses `pull_request_target`.
- A pull request from a fork runs nothing: each job of `ci` skips it, and the repository asks for approval before a workflow of an outside contributor runs.
- Each job has only the permissions that it needs. The build jobs read only. The job `dry-run` also gets `actions: read`, to read the list of the jobs of the run. Only the job `release` gets `contents: write` (the draft) and `packages: write` (GHCR, with the `GITHUB_TOKEN` of the job). It pushes the tags `v*` and `images-*` over SSH with the deploy key of `KNOLL_TAG_DEPLOY_KEY`, never with the `GITHUB_TOKEN`: the tag ruleset lets only the admin and deploy keys create these tags. The job `regenerate` of the workflow `dependabot-licenses` gets `contents: write` and `actions: write` only for a Dependabot pull request (see [Dependabot pull requests](#dependabot-pull-requests)).
- The release secrets are only in the environment `release`. Only the job `release` uses it. The job waits for the approval of `mburakdonmez`, and the environment accepts only `main` and the tags `v*`. A dry run never uses the environment.
- The workflows use only actions of GitHub: `actions/checkout`, `actions/setup-go`, `actions/upload-artifact` and `actions/download-artifact`. Each one is pinned to a full commit SHA, with its version in a comment. Bun comes from its GitHub release, checked with the SHA-256 in `.github/actions/setup-bun/action.yml`. QEMU comes from the Ubuntu archive. `scripts/release-ghcr.sh` logs in to GHCR with `docker login --password-stdin`.
- The job `release` writes each key to a file with mode 0600 in `$RUNNER_TEMP/keys`, and removes the folder at the end, also after a failure. No key goes to a command line or to the log.

### Dependabot pull requests

A Dependabot pull request that changes `go.mod`, `go.sum`, `ui/package.json` or `ui/bun.lock` must also change `THIRD_PARTY_LICENSES` and `NOTICE`. Else `scripts/third-party-licenses.sh --check` in `ci` fails. The workflow `dependabot-licenses` (`.github/workflows/dependabot-licenses.yml`) adds this change:

1. It runs only when Dependabot pushed the commit (`github.actor` is `dependabot[bot]`), Dependabot opened the pull request, and the branch is a `dependabot/` branch of this repository.
2. It installs the UI packages with `bun install --frozen-lockfile --ignore-scripts` and runs `scripts/third-party-licenses.sh`. No code of a dependency runs: no install script, no build, no test. The script only reads the module and package files.
3. When the two files changed, it pushes one commit to the Dependabot branch with the `GITHUB_TOKEN`. The commit message has `[dependabot skip]`, so Dependabot can still rebase the branch. The next push of Dependabot starts the workflow again.
4. A push with the `GITHUB_TOKEN` starts no `pull_request` run. So the job starts `ci` on the branch with `workflow_dispatch`. The checks of this run show on the new commit of the pull request.

Why it is safe:

- A workflow that Dependabot starts gets a read-only `GITHUB_TOKEN` and no Actions secrets. The `permissions` key of the job gives the token more access ([GitHub docs: Changing `GITHUB_TOKEN` permissions](https://docs.github.com/en/code-security/reference/supply-chain-security/troubleshoot-dependabot/dependabot-on-actions#changing-github_token-permissions)). The workflow uses no secret.
- The token has `contents: write` only in a job that runs no dependency code, and only the push step reads it. The checkout keeps no credentials, and the job uses no module cache.
- A pull request from a fork, or a push by another user to a Dependabot branch, skips the job.
- Events of the `GITHUB_TOKEN` start no new workflow run, except `workflow_dispatch` and `repository_dispatch` ([GitHub docs: Triggering a workflow from a workflow](https://docs.github.com/en/actions/how-tos/write-workflows/choose-when-workflows-run/trigger-a-workflow#triggering-a-workflow-from-a-workflow)). So the push cannot start the workflow again in a loop.

GitHub can also make a `pull_request` run of `ci` for the new commit. This run waits for an approval in the pull request. The `workflow_dispatch` run already checks the same commit, so you do not have to approve it.

When the job fails, read its log. When Dependabot pushed again during the run, the push of the job fails, and the run for the new commit of Dependabot makes the files. To make the files by hand, run the commands in [Make the files again](licenses.md#make-the-files-again) on the branch and push.

### One-time setup

| Where | Setting |
|---|---|
| Settings, Actions, General | **Allow mburakdonmez, and select non-mburakdonmez, actions and reusable workflows**, with only **Allow actions created by GitHub**. **Require actions to be pinned to a full-length commit SHA**. |
| Settings, Actions, General | Fork pull request workflows: **Require approval for all external contributors**. |
| Settings, Actions, General | Workflow permissions: **Read repository contents and packages permissions**. The jobs ask for more where they need it. |
| Settings, Environments | The environment `release`: required reviewer `mburakdonmez` (self-review allowed), deployment branches and tags: the branch `main` and the tags `v*`. |
| The environment `release` | The 4 secrets in the table below |
| The packages `knoll` and `knoll-dind` | Package settings, **Manage Actions access**: add the repository `mburakdonmez/knoll` with the role **Write**. |
| `mburakdonmez/homebrew-knoll` | Settings, **Deploy keys**: the public key of `KNOLL_TAP_DEPLOY_KEY`, with **Allow write access** |
| `mburakdonmez/knoll` | Settings, **Deploy keys**: the public key of `KNOLL_TAG_DEPLOY_KEY` (title `knoll release tags`), with **Allow write access**. Add no other deploy key with write access: the tag ruleset lets every deploy key create release tags. |
| `mburakdonmez/knoll` | Settings, **Rules**, **Rulesets**: the tag ruleset for `refs/tags/v*` and `refs/tags/images-*` with the rule **Restrict creations** and the bypass list **Repository admin** and **Deploy keys**, plus a ruleset that blocks the update and the deletion of these tags. |
| The account `mburakdonmez` | Settings, **SSH and GPG keys**: the public key of `KNOLL_SIGNING_KEY` as a **signing key**, so that GitHub shows the tags and the tap commits as verified |

| Secret | Content | Set it with |
|---|---|---|
| `KNOLL_RELEASE_KEY` | The release signing key: the base64 ed25519 seed of the Keychain item "Knoll release signing key" (one line) | `security find-generic-password -s "Knoll release signing key" -a knoll-release -w \| gh secret set KNOLL_RELEASE_KEY --env release -R mburakdonmez/knoll` |
| `KNOLL_SIGNING_KEY` | The OpenSSH private key (no passphrase) that signs the tags and the tap commits | `gh secret set KNOLL_SIGNING_KEY --env release -R mburakdonmez/knoll <~/.ssh/knoll-signing` |
| `KNOLL_TAP_DEPLOY_KEY` | An OpenSSH private key (no passphrase) whose public key is a deploy key with write access on `mburakdonmez/homebrew-knoll` | `ssh-keygen -t ed25519 -N "" -C knoll-release-tap -f tap-key`, then `gh secret set KNOLL_TAP_DEPLOY_KEY --env release -R mburakdonmez/knoll <tap-key`, add `tap-key.pub` as the deploy key, and delete both files |
| `KNOLL_TAG_DEPLOY_KEY` | An OpenSSH private key (no passphrase) whose public key is a deploy key with write access on `mburakdonmez/knoll`. It pushes the tags `v*` and `images-*`. | `ssh-keygen -t ed25519 -N "" -C knoll-release-tags -f tag-key`, then `gh secret set KNOLL_TAG_DEPLOY_KEY --env release -R mburakdonmez/knoll <tag-key`, then `gh repo deploy-key add tag-key.pub -R mburakdonmez/knoll --allow-write --title "knoll release tags"`, and delete both files |

The values go from stdin to GitHub. They never show on the screen or in the shell history.

## Release on a Mac

`scripts/release.sh` builds the same release on a Mac, with a Linux build host. Use it when GitHub Actions is not available.

### What you need

| Where | What |
|---|---|
| The Mac (Apple silicon) | Go (the version in `go.mod` or later), Bun 1.4.4, the Xcode command line tools, `makensis` and `zstd` (`brew install makensis zstd`) |
| The Mac | `gh`, signed in to the account `mburakdonmez` (`gh auth login`). The script uses `gh auth token --user mburakdonmez`. Set `KNOLL_GH_USER` for another account. |
| The Mac | The release signing key in the login Keychain (item "Knoll release signing key"). See [Release signing key](#release-signing-key). |
| A Linux build host | An x86_64 machine that the Mac reaches over ssh, with Docker, `docker buildx` and `zstd` (`sudo apt-get install zstd`). It builds the Linux packages and the amd64 den images. Set `KNOLL_LINUX_HOST` to its ssh target, for example `build@linux-builder.example.org`. The script uses OpenSSH (`KNOLL_LINUX_SSH`). Set `KNOLL_LINUX_HOST=local` to use Docker on the Mac. Without `KNOLL_LINUX_HOST`, the script stops. |
| The Mac | The arm64 build VM, for the arm64 den images: run `scripts/release-builder.sh setup` once. See [The arm64 build VM](#the-arm64-build-vm). Without it, the Linux build host builds arm64 with QEMU emulation, which is 4 to 12 times slower. |

### Make a release on a Mac

1. Add the section to `CHANGELOG.md`, commit, and push `main`.
2. Check the steps without a change: `scripts/release.sh --dry-run x.y.z`. A dry run shows each check that stops a release (for example "check out main first") and continues, so it also works on a branch. It shows the images decision (`images: reuse images-<imgver>` or `images: build images-<imgver>`), the builds, the checksums and the signing step. It builds, tags, uploads and signs nothing.
3. Make the release: `scripts/release.sh x.y.z` (or `make release RELEASE=x.y.z`). When the images did not change, the build takes about 3 minutes. The upload of about 430 MB starts during the build and ends about 2 minutes after it. When it must build the images, the build takes about 13 minutes, then the images upload of about 1 GB.
4. Open the release page and make sure that it shows every file in the table below.

The script stops at the first error. Correct the cause, then run the same command again. The script keeps the files that are complete and continues. Use `--clean` to build every file again. Use `--skip-upload` to build and check the files without a tag or a release. `--skip-upload` also runs on a branch and with changes in the working tree.

| Option | What it does |
|---|---|
| `--dry-run` | Shows the steps and the images decision. Builds and changes nothing. |
| `--skip-upload` | Builds and checks the files. No tag, no GitHub release, no tap update, no images release. |
| `--skip-tap` | Does not update the Homebrew tap. |
| `--clean` | Deletes `dist/x.y.z/` first and builds every file again. It keeps `dist/images-<imgver>/`. |
| `--rebuild-images` | Builds the den images again and uploads them to the draft `images-<imgver>`. A published `images-<imgver>` cannot change: the script stops at the start. See [A published release](#a-published-release). |
| `--rebuild-builder` | Builds the image of the Linux build container again (`KNOLL_REBUILD_BUILDER=1`). Without it, the script builds that image only when it is missing, or when `scripts/linux-builder.Dockerfile` or the Go version changed. |
| `--preflight` | Runs the checks that stop a release, and prints the decisions as `key=value` lines (`version`, `imgver`, `images`, `release`). It builds nothing and needs no build tool, no signing key and no GHCR login. The job `prepare` runs it. |

A file that is in `dist/x.y.z/` already is not built again, and the script needs only the build tools of the files that it builds. So the job `release` of the workflow, with every file in `dist/x.y.z/`, needs no Mac tool.

`KNOLL_UPLOAD_JOBS` sets how many files upload at the same time (default 4). `KNOLL_UPLOAD_JOBS=1` sends one file at a time.

`KNOLL_RELEASE_EMAIL` sets the release email: the email of the tags, of the tap commit and of the check of the commit identities (see step 1 below). Only the last release tag counts. When `HEAD` has no release tag, but origin has some, first run `git fetch --tags origin` (in a shallow clone: `git fetch --unshallow --tags origin`). `KNOLL_RELEASE_EMAIL` is necessary when there is no release tag, and when the last one has no tagger or not the correct tagger. The workflow does not set it, so make the release after such a tag [on a Mac](#release-on-a-mac).

On a GitHub runner (`GITHUB_ACTIONS=true`), the script uses `GH_TOKEN`, not `gh auth token`. `KNOLL_TAP_URL` sets the URL of the tap clone, and `KNOLL_TAG_URL` the URL that pushes the tags `vx.y.z` and `images-<imgver>` (default: `origin`). The workflow uses SSH with a deploy key for both. `KNOLL_RELEASE_KEY_FILE` and `KNOLL_RELEASE_KEY_PUB`: see [Release signing key](#release-signing-key).

### The steps of release.sh

The script does these steps:

1. It makes sure that `main` is checked out, that the working tree has no changes, and that `origin/main` contains `HEAD`. A tag `vx.y.z` that exists must point to `HEAD`. When the release `vx.y.z` is not published, the tag must also be an annotated tag with the release email as its tagger. Else a release stops before the builds, and a dry run shows the message and continues. You can delete a tag that is only local: `git tag -d vx.y.z`. A tag on origin cannot change, so release the next version with `KNOLL_RELEASE_EMAIL`. When the tag is only on origin, the script gets it and makes no second one. The release identity is the name and email of the tagger of the last release tag `vx.y.z` in the history of `HEAD`. The tag of the new version does not count, and a tag with a slash is not a release tag. A ref on origin counts as a release tag only with its exact name. `KNOLL_RELEASE_EMAIL` replaces the email. When there is no such tag, or when it is a lightweight tag without a tagger, a release needs `KNOLL_RELEASE_EMAIL`. Else it stops, and a dry run shows the message and continues. Without a tagger, the name is the email. The log shows the release identity. Each commit since that tag must have the release email as author and as committer. A merge on GitHub also passes: its committer is `noreply@github.com`, and its author is the release email or Dependabot (`49699333+dependabot[bot]@users.noreply.github.com`). For any other commit, the script stops and lists the commit with its two emails. So the author and the committer of a commit in a release never have another address, for example a work address. When `HEAD` has no earlier release tag, the script says that it does not check the commits. The tags `vx.y.z` and `images-<imgver>` get the release identity, never that of the last commit, which can be from Dependabot, or the git identity of the Mac. They are signed when the git configuration of the checkout signs tags (`tag.gpgSign`).
2. It decides about the den images: when the release `images-<imgver>` on GitHub is complete, it uses it and builds no image. Else it builds the images (see [Den images](#den-images)).
3. When the release is new, it makes the GitHub release `vx.y.z` as a draft on `HEAD`, without a tag. A draft that exists gets the new notes and `HEAD`. A version `x.y.z` (also `0.x.y`) is a full release and becomes the latest release (`--latest`), so that `https://github.com/mburakdonmez/knoll/releases/latest/download/install.sh` gives the installer of this release. A version with a suffix, such as `1.0.0-rc.1`, is a pre-release and never the latest. The releases `images-<imgver>` are pre-releases and never the latest. The release notes are the `CHANGELOG.md` section, the install commands and a link to `images-<imgver>`. When the release is published already, `dist/x.y.z/` must have every file of the release with the same SHA-256. Else the script stops here (see [A published release](#a-published-release)).
4. It builds the UI once. Then these steps run at the same time, each with a log in `dist/x.y.z/.logs/<step>.log`:
   - `checks`: `go test ./...` and the UI checks (`typecheck`, `lint`, `test`), once for each commit.
   - `cli-archives`, `macos-app`, `windows-app`: the files on the Mac.
   - `linux-app`: the Linux packages, in an Ubuntu 22.04 container on the Linux build host. The image of that container has the label `knoll.builder`: a hash of `scripts/linux-builder.Dockerfile` and the Go version. When the image on the host has the same label, the script uses it and does not build it. A build asks Docker Hub for `ubuntu:22.04` also when the image is in the cache, so a registry that does not answer stops it.
   - `images`, only when step 2 decided to build: the den images into `dist/images-<imgver>/`.

   While the steps run, each file goes to the draft when its step is done, up to 4 files at the same time. A release that is published already gets no file.
   When a step fails, the script stops the other steps and the uploads, and shows the end of the log of the failed step. The draft stays. Nobody but the repository members sees a draft.
5. It makes sure that each CLI archive has the binary for its OS and CPU, plus `LICENSE`, `NOTICE` and `README.md`, and that no binary is an `UPDATETEST=1` test build. It runs the binary of the machine (macOS arm64 on the Mac, Linux amd64 in the workflow). When it built the images, it makes sure that the manifest lists each image file with its size, and signs the `SHA256SUMS` of the images. Then it writes the `SHA256SUMS` of the release and signs it into `SHA256SUMS.sig` with the release signing key. For a published release, it writes and signs nothing: it uses the `SHA256SUMS` and `SHA256SUMS.sig` of the release (step 3).
6. When it built the images, it publishes the release `images-<imgver>` first. Else it makes sure again that `images-<imgver>` is complete.
7. It makes the tag `vx.y.z` on `HEAD` with the release identity (step 1) and pushes it. It uploads the files that the release does not have with the same SHA-256 (GitHub gives the SHA-256 of each file), up to 4 at the same time, plus `SHA256SUMS` and `SHA256SUMS.sig`. When an upload fails, for example GitHub ends a stalled upload with HTTP 408 on a slow link, the other files continue, and the script tries the failed files again up to 5 times. After that, run the same command again: it continues with the missing files. When every file is on the release with the SHA-256 of `SHA256SUMS`, it publishes the release.
8. It writes the Homebrew formula and cask for the release, in the mode that matches the visibility of the Knoll repository, and pushes them to the tap (see [Homebrew tap](#homebrew-tap)).

Each log line starts with the time, so the log shows how long each part takes.

### A published release

The scripts never change the files of a published release: users and the in-app updater can have them already. When immutable releases are on for the repository, GitHub also refuses the change for each release published after that: nobody can add, replace or remove a file, or move the tag. The messages of the scripts say which applies: the release is immutable, or the setting (`GET /repos/{owner}/{repo}/immutable-releases`) is on or off. A release published before the setting was on is not immutable. So the scripts stop before they build or upload:

- `scripts/release.sh x.y.z` for a published `vx.y.z` downloads `SHA256SUMS` and `SHA256SUMS.sig` from the release and checks the signature. It continues only when `dist/x.y.z/` has every file of the release with the SHA-256 of the release and of its `SHA256SUMS`, for example to finish the GHCR images or the tap after an error. It does not write or sign a new `SHA256SUMS`. Else it stops at the start.
- `scripts/release.sh` stops at the start when it must build the den images and `images-<imgver>` is published (`--rebuild-images`, or a published `images-<imgver>` that is not complete).
- `scripts/images-release.sh publish` stops before any upload when `images-<imgver>` is published.
- The workflow `release` stops in its job `prepare` when the release is published.

To correct a published release, release a new version. For new den images, change the image sources, so that the images version changes. When the job `release` failed after the publish, select **Re-run failed jobs** in its run: it has the same files, so it finishes GHCR and the tap. Without that run, finish one part by hand, on the commit of the tag:

| Part | Commands |
|---|---|
| The server images on GHCR | `scripts/release-ghcr.sh publish x.y.z` |
| The Homebrew tap | `gh release download vx.y.z -R mburakdonmez/knoll -p SHA256SUMS`, then `packaging/homebrew/generate.sh --public --sums SHA256SUMS --out <tap checkout> x.y.z` (without `--public` for the private mode), then commit and push the tap |

## Release files

| File | What it is | Job of the workflow (on a Mac) |
|---|---|---|
| `knoll_<v>_<os>_<cpu>.tar.gz` | The `knoll` CLI and server for `darwin` or `linux`, `amd64` or `arm64`. Static (`CGO_ENABLED=0`). | `cli` (the Mac) |
| `knoll_<v>_windows_<cpu>.zip` | The same for Windows, `amd64` or `arm64` | `cli` (the Mac) |
| `Knoll-<v>-macos-universal.dmg` | The desktop app for Apple silicon and Intel, with `knoll` in `Contents/Resources/bin`. Ad-hoc signed. | `macos` (the Mac) |
| `Knoll-<v>-macos-universal.zip` | The same app in a `.zip` | `macos` (the Mac) |
| `Knoll-<v>-windows-amd64-setup.exe` | The desktop app installer (NSIS). It installs for the current user, without administrator rights. The uninstaller removes the `knoll` command that the app put on the PATH. | `windows` (the Mac, cross-build) |
| `Knoll-<v>-windows-amd64.zip` | The desktop app and `knoll.exe` without an installer | `windows` (the Mac, cross-build) |
| `knoll_<v>_amd64.deb` | The desktop app (`knoll-desktop`) and `/usr/bin/knoll` for Debian and Ubuntu | `linux` (the Linux build host) |
| `Knoll-<v>-linux-x86_64.AppImage` | The desktop app with `knoll` inside. Needs glibc 2.35 or later. | `linux` (the Linux build host) |
| `install.sh` | The CLI installer for macOS and Linux: `curl -fsSL https://github.com/mburakdonmez/knoll/releases/latest/download/install.sh \| sh`. A copy of `scripts/install.sh` of the release commit. | `release` (the Mac) |
| `install.ps1` | The CLI installer for Windows: `irm https://github.com/mburakdonmez/knoll/releases/latest/download/install.ps1 \| iex`. A copy of `scripts/install.ps1` of the release commit. | `release` (the Mac) |
| `SHA256SUMS` | The SHA-256 of each file above, the installer scripts too. The installer scripts, the Homebrew tap and the updater use it. | `release` (the Mac) |
| `SHA256SUMS.sig` | The base64 ed25519 signature of `SHA256SUMS`. The updater uses nothing without it ([Updates](updates.md#security)). | `release` (the Mac) |

The den images are not in this release. They are in the release `images-<imgver>` (see below).

Not built: Linux desktop packages for arm64, and a Windows installer for arm64. The server container images go to GHCR (see [Server images on GHCR](#server-images-on-ghcr)).

On Windows, the app puts `knoll` on the user PATH when it starts (setting **Install CLI**, on by default). The installer does not change the PATH.

## Installer tests

`scripts/install-test.sh` (Linux, macOS) and `scripts/install-test.ps1` (Windows) run the installer scripts as a user does, on GitHub-hosted runners: ubuntu-24.04, ubuntu-24.04-arm, macos-15 and windows-2025.

| Check | install.sh | install.ps1 |
|---|---|---|
| The piped install | `cat scripts/install.sh \| sh -s -- --bin-dir <temp>`, with a temporary `HOME` | `irm http://127.0.0.1:<port>/install.ps1 \| iex` in Windows PowerShell 5.1 and in PowerShell 7, with the options in `KNOLL_INSTALL_*` variables |
| The new binary runs | `knoll --version` | `knoll.exe --version` |
| A tampered archive | An archive that does not match `SHA256SUMS` stops the install with "checksum mismatch", and installs nothing | The same with a `.zip` |
| No admin rights | A fake `sudo` that fails is first on `PATH` and in `KNOLL_SUDO`: the test fails when the script calls it. `/etc/knoll`, `/usr/local/bin/knoll`, `/usr/local/lib/knoll`, `knoll-root.service`, and the LaunchDaemon and helper tool of macOS do not change. | `%ProgramFiles%\Knoll`, `%ProgramData%\Knoll`, the service `KnollRoot` and the user PATH do not change |

The workflow `ci` installs the newest published release from GitHub, without a token. While the repository is private, it skips that download with a notice and runs the other checks. The job `install-test` of the workflow `release` installs the new CLI archives of the job `cli`, served with `python3 -m http.server` on 127.0.0.1, and checks that `knoll --version` gives the new version. Run the same on your machine: `scripts/install-test.sh --archives <folder with knoll_<v>_<os>_<cpu>.tar.gz> --want <v>`.

## Den images

`<imgver>` is `images.Version` (`go run ./images/build -version`), a hash of `images/desktop` and `images/shell`. Many Knoll versions have the same `<imgver>`. So the images of one `<imgver>` are in one GitHub release, `images-<imgver>` (for example `images-a89ac5c25aec`). It is a pre-release with the title "Knoll den images `<imgver>`", and its tag is on the last commit that changed the image sources. `scripts/images-release.sh publish` makes this tag as an annotated tag, with the release identity and signed as the tag `vx.y.z`, and pushes it before it makes the release (`gh release create --verify-tag`).

| File of `images-<imgver>` | What it is |
|---|---|
| `knoll-image-<kind>-<imgver>-linux-<cpu>.tar.zst` | The den image `knoll/<kind>:<imgver>` (`desktop` or `shell`, `amd64` or `arm64`) for `docker load` |
| `knoll-images-<imgver>.json` | The manifest of the den images. Nodes read it to prepare their images. |
| `SHA256SUMS` | The SHA-256 of the 4 images and the manifest |
| `SHA256SUMS.sig` | The base64 ed25519 signature of `SHA256SUMS`, with the release signing key |

### Where the signature is

The `SHA256SUMS.sig` of `images-<imgver>` signs the image files. The `SHA256SUMS` of a Knoll release `vx.y.z` does not list them. A node checks the images exactly as it checked them in the Knoll release before:

1. It reads `images-<imgver>` for the `<imgver>` that is built into it. It never reads the images of another `<imgver>`.
2. The signature of `SHA256SUMS` must verify with the keys that are built into the node (`internal/update/release_pub.key`). The same release signing key signs both releases.
3. The manifest and each image file must match `SHA256SUMS`. The manifest must have `"version": "<imgver>"`, and the loaded image must have the tag `knoll/<kind>:<imgver>`.

### How a node finds the images

A node reads `images-<imgver>` from its release source: GitHub with the update token, or `KNOLL_UPDATE_BASE` (`<base>/download/images-<imgver>/`). A relay serves the images release of its own version at `/releases/download/images-<imgver>/`, with the same checks as its other release files. When `images-<imgver>` does not exist (HTTP 404), the node reads the images from the release of its own version. When neither has the images, the image row says `Release images-<imgver> not found` and offers a build on the node. Nothing falls back silently.

### Reuse or build

`scripts/images-release.sh check` decides. It prints `complete`, `missing` or `partial`, and the reason on stderr. Complete means all these:

- `images-<imgver>` has the 4 images, the manifest, `SHA256SUMS` and `SHA256SUMS.sig`.
- The signature verifies with `release_pub.key`, and `SHA256SUMS` lists exactly the 4 images and the manifest.
- The manifest matches `SHA256SUMS`, and each image file on GitHub has the size that the manifest gives.

When the release is complete, `release.sh` builds and uploads no image. Else, it builds all 4 images and uploads them. A published `images-<imgver>` cannot get new files: when it is not complete, change the image sources, so that the images version changes. In this case `release.sh` stops at the start.

| Command | What it does |
|---|---|
| `scripts/images-release.sh check` | Prints `complete`, `missing` or `partial` for `images-<imgver>` |
| `scripts/images-release.sh sign DIR` | Writes `DIR/SHA256SUMS` of the images and the manifest, and signs it |
| `scripts/images-release.sh publish DIR` | Makes `images-<imgver>` when missing, or uploads the signed files of `DIR` to the draft `images-<imgver>` and publishes it. Then runs `check`. It stops before any upload when `images-<imgver>` is published. |
| `scripts/images-release.sh migrate vx.y.z` | Publishes `images-<imgver>` from the image files of an older Knoll release. It checks the old signature and checksums, signs a new `SHA256SUMS`, and builds nothing. |

### Build the images

`scripts/build-images.sh` builds the images. The amd64 and the arm64 images build at the same time, each natively on its own host, with a log in `$DIST/.logs/images-<cpu>.log`. In the workflow, the job `images` runs it on an x64 and on an arm64 runner, each for the 2 images of its CPU, in the Docker engine of the runner. Then the job `release` writes the manifest of the 4 files (`--no-build`).

| CPU | Host on a Mac |
|---|---|
| amd64 | The Linux build host (`KNOLL_LINUX_HOST`) |
| arm64 | `KNOLL_ARM64_HOST` (with `KNOLL_ARM64_SSH`) when set. Else the arm64 build VM on the Mac. Else the Linux build host with QEMU emulation. |

For each CPU, the script does these steps:

1. It sends `images/desktop` and `images/shell` of `HEAD` to the host. The image sources must have no uncommitted changes, because `<imgver>` is a hash of them.
2. It makes a new buildx builder `knoll-release-images-<cpu>` (no cache, so the images get the current packages).
3. For each image, desktop first, it builds `linux/<cpu>`, exports a `docker save` archive with uncompressed layers and the tag `knoll/<kind>:<imgver>`, and compresses it with `zstd -19 --long=27`. These are the same Dockerfiles and the same settings for both hosts.
4. It copies the file to `$DIST` and makes sure that it has all the bytes.
5. Smoke test, in the arm64 build VM: it loads the image with `docker load`, makes sure that its CPU is the expected one, and runs it. The desktop image must run `xdotool --version` and `ffmpeg -version`. The shell image must run a command through its entrypoint. Then it removes the image. amd64 images run with QEMU in the VM. Without the VM, an image that builds in the Docker engine of this machine for its own CPU (a GitHub runner) gets the smoke test in that engine. Else the script says that it skips the smoke test.
6. It removes the builder, the work directory and the commands of the job from the host, also when the build fails.

Then it writes the manifest, and makes sure that each file has the tag `knoll/<kind>:<imgver>`.

The manifest:

```json
{
  "version": "<imgver>",
  "images": [
    {"kind": "desktop", "os": "linux", "arch": "amd64", "file": "knoll-image-desktop-<imgver>-linux-amd64.tar.zst", "size": 276443057, "image_size": 1043741696}
  ]
}
```

`size` is the bytes of the file. `image_size` is the bytes of the archive without compression, close to the size of the image on the engine. `SHA256SUMS` lists every image file and the manifest.

To build images without a release: `DIST=/tmp/images scripts/build-images.sh desktop/amd64 shell/amd64`. `--list` shows the file names, `--dry-run` shows the steps, and `--no-build` only writes the manifest of the image files that are in `$DIST`.

### The arm64 build VM

The arm64 build VM is a Lima VM named `knoll-release-builder` in `~/.lima` on the Mac (Apple silicon). It runs Ubuntu with native arm64 Docker, buildx and `zstd`, and QEMU for amd64 (for the smoke test only). It has 8 CPUs, 10 GiB of memory, an 80 GiB disk, no mounts and no display. `scripts/release-builder.sh` downloads its own `limactl` (the Lima version that Knoll pins, checked with its SHA-256) into `~/.cache/knoll-release-builder`. It does not use the Lima VM of the Knoll app or `~/.knoll`.

One-time setup (about 3 minutes):

1. Run `scripts/release-builder.sh setup`.
2. Make sure that the last lines show `Docker <version> arm64` and the buildx version.

`build-images.sh` finds the VM by itself and starts it when it is stopped. Other commands of `scripts/release-builder.sh`:

| Command | What it does |
|---|---|
| `start` | Starts the VM and registers QEMU for amd64 |
| `stop` | Stops the VM. Its disk stays. |
| `status` | Shows `Running`, `Stopped` or `missing` |
| `delete` | Deletes the VM |
| `env` | Shows `KNOLL_ARM64_HOST` and `KNOLL_ARM64_SSH` for the VM |

### Compression: zstd

The image files use zstd, because every supported engine loads a zstd `docker save` archive. `docker load` reads zstd since Docker Engine 23.0 (moby pull request 41759). Every pinned engine is newer. Test of 2026-10-29: a small image (`FROM busybox`), saved, compressed with zstd and with gzip, loaded, then run.

| Engine | dockerd | Image store | zstd | gzip |
|---|---|---|---|---|
| Docker Desktop (WSL, default socket) | 29.3.1 | classic (`overlay2`) | loads and runs | loads and runs |
| Docker Engine with gVisor (`/run/docker-gvisor.sock`) | 29.9.2 | containerd (`overlayfs`) | loads and runs | loads and runs |
| Static Docker, the pin of the built-in engine (macOS VM, Linux, WSL) | 29.9.2 | classic (`overlay2`) | loads and runs | loads and runs |
| Static Docker, the pin of the built-in engine | 29.9.2 | containerd (`overlayfs`) | loads and runs | loads and runs |

The full desktop and shell amd64 files (`zstd -19 --long=27`) also load on Docker Desktop 29.3.1 (classic) and on Docker 29.9.2 (containerd). When you change the pinned Docker version (`internal/engine/versions.go`) to one before 23.0, change the image files to gzip.

### Release times

The workflow, measured on 2026-12-15 with dry runs (images `af23c8ff53a4` built on both runners). The first run had empty Go caches.

| Job | First run | Second run |
|---|---|---|
| `prepare` | 33 s | 35 s |
| `checks` | stopped by a failure | 233 s (test), 48 s (Windows) |
| `ui` | 19 s | 20 s |
| `cli` | 325 s | 54 s |
| `macos` | 205 s | 59 s |
| `windows` | 148 s | 125 s |
| `linux` | 399 s | 359 s |
| `images` amd64 (desktop 405 s, shell 58 s, with the smoke tests) | 508 s | 529 s |
| `images` arm64 (desktop 189 s, shell 43 s, with the smoke tests) | 321 s | 301 s |
| `dry-run` (`release.sh --skip-upload` 14 s, images manifest and signature 48 s, GHCR images 98 s) | not run | 236 s |
| From the first job to the end | | 13.4 min |

Without the images (a third dry run, images reused): `linux` is the longest build job (410 s), and the run took 11.2 min from the first job to the end (`dry-run` 195 s, GHCR images 100 s of it). A release has the approval and the job `release` (upload, GHCR, tap) after the builds.

On a Mac:

Measured on 2026-11-01 and 2026-11-02, images `a89ac5c25aec`. The amd64 images take the longest now. The checks and the app packages finish while the images build.

| Step | Before (QEMU, one image after the other) | Now |
|---|---|---|
| desktop arm64 | 1621 s (QEMU on `linux-box`) | 141 to 313 s (arm64 build VM, native, 2 runs) |
| shell arm64 | 424 s (QEMU on `linux-box`) | 35 to 42 s (arm64 build VM, native, 2 runs) |
| desktop amd64 | 851 s | 574 s (`linux-box`, at the same time as arm64) |
| shell amd64 | 99 s | 88 s |
| All 4 images | about 50 min (2995 s, one after the other) | 740 s, 12.3 min (amd64 and arm64 at the same time, with the smoke tests) |
| Release when the images did not change | about 60 to 70 min (the images were built again) | 181 s, 3 min (`--skip-upload --clean`, images reused, measured one time with a warm Go build cache) |
| Upload of the 14 release files (433 MB), on the Mac over the VPN | 467 s and 349 s (two earlier releases), one file at a time after the build | 119 s after the build (measured 2026-12-08 with the files of an earlier release on a test draft: up to 4 files at the same time, the files of each step as soon as it is done). One file at a time: 66 to 70 s for 80 MB; 4 at the same time: 31 to 41 s. |

### Sizes and times

Measured on `linux-box` (12 cores), images `c08dc32373b2`:

| Image | Build | Archive | zstd -19 (time) | gzip -9 | Load (zstd) |
|---|---|---|---|---|---|
| desktop amd64 | 3.6 min | 1.04 GB | 276 MB (4 min) | 365 MB | 55 s (classic), 47 s (containerd) |
| shell amd64 | 41 s | 204 MB | 45 MB (1 min) | 69 MB | 7 s |
| desktop arm64 (QEMU) | 21 min | 1.05 GB | 264 MB (2.3 min) | 350 MB | not measured |
| shell arm64 (QEMU) | 6.6 min | 232 MB | 44 MB (40 s) | 67 MB | not measured |

zstd files are 24 to 35% smaller than gzip. xz is 7% smaller than zstd, but compression takes 5 times longer and a load takes 1.5 times longer.

### Test mirror

`scripts/test-mirror.sh` makes a release mirror for an `UPDATETEST=1` build, signed with a test key. Use it to test a release prepare without a release:

1. Build the amd64 images on the Linux build host: `KNOLL_LINUX_HOST=<ssh target> scripts/test-mirror.sh 0.3.0 /tmp/knoll-test-mirror`. To use image files that you have, add `--from <dir>` (no build).
2. Serve the mirror: `scripts/test-mirror.sh --serve /tmp/knoll-test-mirror` (bun, port 8765, HTTP range requests work).
3. Build Knoll with `UPDATETEST=1 VERSION=v0.3.0` and run it with the two values that step 1 printed: `KNOLL_UPDATE_BASE=http://127.0.0.1:8765` and `KNOLL_UPDATE_TEST_PUBKEY=<test public key>`.

The mirror has `download/images-<imgver>/` with the image files, the manifest, `SHA256SUMS` and `SHA256SUMS.sig`. `download/v<version>/` and `latest/download/` have the `--add` files with their own signed `SHA256SUMS`. `--old-layout` puts the images in `download/v<version>/`. The test key is `<mirror>/test.key` (made when missing; `--key` uses another). The script refuses a key of `internal/update/release_pub.key`. `--add FILE` adds more files, for example a CLI archive for an app update test. `--arch amd64,arm64` adds arm64.

## Server images on GHCR

After the GitHub release, `scripts/release-ghcr.sh publish x.y.z` publishes the server images `ghcr.io/mburakdonmez/knoll` (`deploy/docker/Dockerfile`) and `ghcr.io/mburakdonmez/knoll-dind` (`deploy/dind/Dockerfile`) for `linux/amd64` and `linux/arm64`. `release.sh` runs it before the Homebrew tap. Before it builds anything, `release.sh` runs `scripts/release-ghcr.sh check x.y.z`, so a release that cannot publish the images stops before the tag.

In the workflow, the job `release` logs in with its `GITHUB_TOKEN` (`KNOLL_GHCR_TOKEN`, permission `packages: write`), and builds arm64 with QEMU from the Ubuntu archive. The repository must have the role **Write** in **Manage Actions access** of both packages. The dry run builds both images into a local `registry:2` on the runner.

What you need on the Mac:

- Docker Desktop, running, with `docker buildx`.
- The scope `write:packages` on the gh token of `mburakdonmez`. The script uses `gh auth token --user mburakdonmez`, never the active gh account. To add the scope: `gh auth refresh -h github.com -s write:packages`. `KNOLL_GHCR_USER` selects another account.

The script does these steps:

1. It logs in to `ghcr.io` with the gh token (or `KNOLL_GHCR_TOKEN`), in a temporary `DOCKER_CONFIG`. The token never goes into `~/.docker/config.json`. For `ghcr.io`, the tag `vx.y.z` must point to `HEAD`.
2. It skips an image when `ghcr.io` has the tag `x.y.z` with an index for both CPUs. A new run after a failure builds only what is missing.
3. It builds both images at the same time with the buildx builder `knoll-release-ghcr` on Docker Desktop: arm64 natively, amd64 with emulation. Only a few `RUN` steps run emulated, because the UI and Go stages cross-compile. The context is `git archive HEAD`. The logs are in `dist/x.y.z/.logs/ghcr-<image>.log`. The builder keeps its cache for the next release. The base images are pinned by digest in the Dockerfiles, and Dependabot updates them. The OS packages of the `knoll` runtime stage are installed again each time. The `knoll` binary of the image is built with the `golang:<x.y.z>-alpine` image of `deploy/docker/Dockerfile`. Its Go version must be the Go version of `go env GOVERSION`, the same Go as the other release files: `check` and `publish` stop when they differ. The workflow gets the newest Go patch release (`check-latest`), so a new Go patch release needs a new golang tag and digest in the Dockerfile before the next release.
4. It pushes `x.y.z` (OCI index, no attestations), with the OCI labels and index annotations `source`, `description` and `licenses`.
5. It points `x.y` to `x.y.z` when no newer `x.y.*` tag exists on `origin`, and `latest` to `x.y.z` when no newer `vx.y.z` tag exists. 0.x versions get `latest` too, because the compose files use `latest`. A version with a suffix gets only `x.y.z`.

Measured on 2026-12-08 (Mac, 11 CPUs): 85 s with an empty cache, 29 s with the cache of a previous release, 4 s when the registry has both images. Building amd64 natively on `linux-box` was not faster (117 s with an empty cache, 93 s with warm cache mounts, amd64 only).

| Command or variable | What it does |
|---|---|
| `scripts/release-ghcr.sh --dry-run publish x.y.z` | Shows the decision and the commands. `release.sh --dry-run` runs it. |
| `KNOLL_GHCR=0` | `release.sh` does not publish the images. |
| `KNOLL_GHCR_REPO=127.0.0.1:28200/mburakdonmez` | A test registry instead of `ghcr.io/mburakdonmez`, for example `registry:2` on `127.0.0.1:28200`. No login. |

One time, after the first push: GHCR makes a new package private. Open the package settings of `knoll` and of `knoll-dind` (https://github.com/users/mburakdonmez/packages/container/knoll/settings), select **Change visibility**, then **Public**. Then `docker pull ghcr.io/mburakdonmez/knoll:latest` works without a login. The label `org.opencontainers.image.source` connects each package to the repository.

To remove the build cache: `docker buildx rm knoll-release-ghcr`.

## Homebrew tap

The tap is the repository [mburakdonmez/homebrew-knoll](https://github.com/mburakdonmez/homebrew-knoll). `packaging/homebrew/generate.sh <version>` writes its files from the `SHA256SUMS` of the release. The tap has 2 modes: the public mode for a public Knoll repository, and the private mode for a private one.

`scripts/release.sh` uses the mode that matches the visibility of `mburakdonmez/knoll` (`gh repo view --json visibility`). `KNOLL_TAP_PUBLIC=1` sets the public mode, and `KNOLL_TAP_PUBLIC=0` the private mode. When the tap repository does not exist, the script makes it with the visibility of the Knoll repository. When the mode is public and the tap repository is private, the script shows a warning: make the tap repository public.

In the workflow, the job `release` clones and pushes the tap over SSH with the deploy key of the secret `KNOLL_TAP_DEPLOY_KEY` (`KNOLL_TAP_URL=git@knoll-tap:mburakdonmez/homebrew-knoll.git`, a host name of the SSH configuration of the job). The host keys of `github.com` come from `https://api.github.com/meta`. The tap commit has the release identity (step 1 of [The steps of release.sh](#the-steps-of-releasesh)) and is signed with `KNOLL_SIGNING_KEY`, the same key as the tag.

| File | Content |
|---|---|
| `Formula/knoll.rb` | The CLI. One archive for each OS and CPU, no bottles. `brew test` runs `knoll --version`. Shell completions come from `knoll completion`. |
| `Casks/knoll.rb` | The desktop app from the `.dmg`. `brew uninstall` quits the app and removes the `knoll` links that the app made. It runs no app code, because the app can be quarantined. It keeps `~/.knoll`. Only `brew uninstall --zap` deletes `~/.knoll`. |
| `README.md` | The install commands. In the private mode, also the token. |
| `LICENSE` | The Apache License 2.0, the same as Knoll |
| `lib/github_private_release_download_strategy.rb` | Only in the private mode: the download strategy for a private repository |

### Public mode

The formula and the cask use the release download URL of each file (`https://github.com/mburakdonmez/knoll/releases/download/v#{version}/<file>`). Homebrew needs no token, and `generate.sh --public` needs no `gh`. A user installs Knoll with these commands:

```sh
brew tap mburakdonmez/knoll
brew trust mburakdonmez/knoll                     # once
brew install --formula mburakdonmez/knoll/knoll   # the CLI
brew install --cask mburakdonmez/knoll/knoll      # the desktop app
```

### Private mode

Homebrew cannot download a file of a private release from its normal URL. So the formula and the cask use the GitHub API URL of each file (`https://api.github.com/repos/mburakdonmez/knoll/releases/assets/<id>`) with `GitHubPrivateReleaseDownloadStrategy`. The strategy sends `HOMEBREW_GITHUB_API_TOKEN`. When the token is not set, the download stops with a message that tells how to set it.

A user installs Knoll with these commands. Git must be able to sign in to GitHub to clone the private tap (for example after `gh auth setup-git`).

```sh
export HOMEBREW_GITHUB_API_TOKEN="$(gh auth token)"
brew tap mburakdonmez/knoll
brew trust mburakdonmez/knoll                     # once
brew install --formula mburakdonmez/knoll/knoll   # the CLI
brew install --cask mburakdonmez/knoll/knoll      # the desktop app
```

If git signs in to GitHub with an account that cannot read the tap, give the token in the tap URL once. Then remove it from the clone:

```sh
brew tap mburakdonmez/knoll "https://x-access-token:$HOMEBREW_GITHUB_API_TOKEN@github.com/mburakdonmez/homebrew-knoll"
git -C "$(brew --repository mburakdonmez/knoll)" remote set-url origin https://github.com/mburakdonmez/homebrew-knoll
```

After the last command, `brew update` needs a git credential helper for the tap clone that can read the repository.

`brew audit --strict` reports one problem for the cask: "Use `sha256 :no_check` when URL is unversioned". The GitHub API URL of a file has no version in it. The cask keeps its `sha256`, because the checksum protects the download. `brew audit --online` also reports that the formula URLs are not reachable, because the audit does not use the download strategy.

### When the Knoll repository becomes public

1. Make the tap repository public.
2. The next `scripts/release.sh x.y.z` writes the public mode. For the current release, write the public mode by hand: `packaging/homebrew/generate.sh --public --out <tap checkout> x.y.z`, then commit and push the tap.

## Signing and notarization

The release files are not signed yet. macOS shows that the app is damaged or from an unknown developer. To open it, run `xattr -dr com.apple.quarantine /Applications/Knoll.app`. Windows SmartScreen shows a warning on the first start.

For signed releases, you need:

| OS | What you need | Change in the scripts |
|---|---|---|
| macOS | A Developer ID Application certificate (Apple Developer Program) and an App Store Connect API key for `notarytool` | In `package-macos.sh`, sign with `codesign --force --options runtime --timestamp --sign "Developer ID Application: …"` (the bundled `knoll` first, then the app). Then run `xcrun notarytool submit <dmg> --wait` and `xcrun stapler staple <dmg>`. Remove the quarantine note from the cask. |
| Windows | An Authenticode code signing certificate (OV or EV) | In `package-windows.sh`, sign `knoll-desktop.exe`, `knoll.exe` and the setup `.exe` with `signtool` or `osslsigncode`, with a timestamp server. |

## Release signing key

The updater installs a release only when `SHA256SUMS.sig` verifies with a public key that is built into Knoll (`internal/update/release_pub.key`, embedded with `go:embed`). The private key is in the macOS login Keychain of the release Mac, item "Knoll release signing key" (account `knoll-release`). A copy is the secret `KNOLL_RELEASE_KEY` of the environment `release` (see [One-time setup](#one-time-setup)). The key never goes into the repository or a command line: `scripts/release-key.sh` passes it on stdin only. In the job `release`, it is in a file with mode 0600 that the job removes at its end.

| Command | What it does |
|---|---|
| `scripts/release-key.sh init` | Makes the key when the Keychain has none, and writes its public key to `internal/update/release_pub.key`. Commit that file. |
| `scripts/release-key.sh check` | Makes sure that the Keychain key is in `release_pub.key`. `release.sh` runs it first. |
| `scripts/release-key.sh public` | Shows the public key and its fingerprint. |
| `scripts/release-key.sh sign FILE` | Writes `FILE.sig` and checks it. |
| `scripts/release-key.sh verify FILE` | Checks `FILE.sig` with `release_pub.key`. |

`KNOLL_RELEASE_KEY_FILE=<file>` makes `check`, `public`, `sign` and `verify` read the key from a file instead of the Keychain. `KNOLL_RELEASE_KEY_PUB=<file>` makes them use other public keys: the dry run of the workflow signs with a throwaway key this way. `release.sh` refuses `KNOLL_RELEASE_KEY_PUB` for a release that publishes. It does not change the keys that check `images-<imgver>` on GitHub (`KNOLL_RELEASE_PUBKEYS` of `scripts/images-release.sh`).

Fingerprint of the current key: `SHA256:c1a2f42d8035782d4850f36d0414dfd8b5866646c1645ae47c56d16ea16f600e`.

Keep a backup of the key: export the Keychain item to an encrypted store that only the release owner can open. Without the key, no installed Knoll accepts a new release, and every user must update by hand once.

### Rotate the key

An installed Knoll trusts only the keys that it was built with. So a new key must ship in a release that is signed with the old key:

1. Run `scripts/release-key.sh rotate`. It makes the item "Knoll release signing key (next)" and adds the new public key to `release_pub.key`. Commit the file.
2. Release. The old key signs this release, and the release trusts both keys.
3. Wait until most installations have this release.
4. Run `scripts/release-key.sh promote`. The new key becomes "Knoll release signing key", and the old public key leaves `release_pub.key`. Commit the file.
5. Set the secret `KNOLL_RELEASE_KEY` to the new key (the command in [One-time setup](#one-time-setup)), then release.

If the private key leaks, rotate at once, and say in the release notes that the old key is no longer trusted.

## Clean up the build host

The Linux build host keeps the image `knoll-release-builder:go<version>` and the Go cache in `~/knoll-dev/release/cache`, so the next release builds faster. To remove them:

```sh
docker image rm knoll-release-builder:go<version>
rm -rf ~/knoll-dev/release
```

`scripts/build-images.sh` removes its buildx builders when it stops. If the Mac lost the connection during a build, remove the builder on the host: `DOCKER_CONFIG=~/knoll-dev/release/docker-config docker buildx rm knoll-release-images-amd64` (`-arm64` in the arm64 build VM). To remove the arm64 build VM, run `scripts/release-builder.sh delete`.
