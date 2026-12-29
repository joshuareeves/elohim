# Cutting a release

How a release is cut, and what to do when something goes wrong. The design and its reasons are in [ARCHITECTURE §14 and §15](../ARCHITECTURE.md#14-technology-stack) and the specs [m1/release-manifest](../specs/m1/release-manifest.md) and [m2/release-workflow](../specs/m2/release-workflow.md).

## What a release is

One tag on `main`, `vX.Y.Z` or for a pre-release such as `vX.Y.Z-alpha.1`, gives one release, with every part at that version:

| Artifact | Where it goes |
|---|---|
| Agent binaries for `linux/amd64`, `linux/arm64` and `windows/amd64` | release files |
| `manifest.json` and `manifest.json.minisig` | release files |
| `compose.yaml`, with which users run the hub: `deploy/compose.yaml` with the owner, the version and the digest of the hub's image filled in | release files |
| Multi-arch agent image | image registry |
| Multi-arch hub image | image registry |

The **manifest** lists each agent binary's SHA-256 and each image's index digest. It is signed with [minisign](https://jedisct1.github.io/minisign/). A hub fetches the manifest for its own version, verifies it with the keys compiled into it, and from then on pins every install and update to those hashes. Agents verify the manifest again before installing an update.

The `elohim` CLI isn't released yet: so far it only prints its version. It will be once it can do something, which is planned with SSH in M6.

## From the text to the release

[GitHub's settings](#githubs-settings) and [the signing key](#the-signing-key) have to be there before the first tag. In the commands on this page, `VERSION` is the tag without its `v`. The manifest holds that bare version; paths and image tags add the `v` back.

```sh
VERSION=0.3.0
```

1. **The orchestrator checks the update from the newest release,** in the source code that gets the tag:

   ```sh
   git fetch origin --tags
   task upgrade-check
   ```

   The first command gets the tag of that release, with which its `compose.yaml` is compared. The second one takes a few minutes and needs the internet. It downloads that release, checks its signature and its `compose.yaml`, and starts its hub with an agent, in containers. Then it backs the hub up, updates it to the version built from the source, and checks that the first admin, the host with its history and the audit log are still there. At the end, it updates the hub to a made-up newer version and goes back to the release, with that release's own `restore`. Which release that is stands in `publishedVersion` in [upgrade_container_test.go](../../cmd/elohim-hub/upgrade_container_test.go), and has to be the newest that users have. A failure has to be cleared up before the tag.
2. **The orchestrator writes what is new** into [CHANGELOG.md](../../CHANGELOG.md), whose beginning says in which form, and checks that a release can be built from the tag:

   ```sh
   go run ./cmd/elohim-release check --tag "v$VERSION" --change-list CHANGELOG.md
   ```

   It stops, and says why, if the tag isn't a valid version, if the change list has no text for it, or if `trusted-keys.json` lists no key.

3. **The orchestrator runs the Go tests on simulated slow machines,** in the source code that gets the tag:

   ```sh
   task slow-tests
   ```

   Some tests depend on timing: they pass here and fail on GitHub's slower machine, and after the tag that costs the version's number. This runs the tests of `task go-test` once on each simulated machine, 5 of them side by side on a PC with 24 processors. Leave the source code as it is meanwhile, and run nothing else that is heavy. Ctrl-C stops everything.

   It names each failed test with its round, and keeps the logs of failed rounds in `.task/slow-tests`. If it names no test, the log says why the round failed: the build failed, for example, or the disk is full.

   **One failed round is enough to stop the release.** Find the cause and fix it, in the test or in the code. Don't just repeat the rounds until they pass, and don't fix it with a retry or a longer wait in the test. After the fix, run the task again, and step 1 too if the code was changed. `main` is pushed only once every round has passed.

   **These rounds haven't run with the real tests yet.** They should take about 40 minutes, which is an estimate from rounds that were run by hand. Until they have run once, a failure can also be the fault of [the script](../../tools/slow-tests.sh) itself. After the first time, the measured duration replaces this paragraph.
4. **`main` is pushed,** with the owner's OK, and has to be green on GitHub.
5. **The orchestrator asks the owner for the OK for this version** and shows the text from the change list.
6. **The orchestrator pushes the tag,** by itself:

   ```sh
   git fetch origin
   git tag "v$VERSION" origin/main
   git push origin "v$VERSION"
   ```

   Only one at a time, never with `--tags`: GitHub [starts no workflow](https://docs.github.com/en/actions/reference/workflows-and-actions/events-that-trigger-workflows#push) when more than three tags are pushed at once. A pushed tag can't be moved or deleted. If it's on the wrong commit, the owner rejects the run, and the next number is taken.

7. **The workflow [release.yml](../../.github/workflows/release.yml) checks and builds.** These are all its jobs:

   | Job | What it does |
   |---|---|
   | `start` | Checks the tag as in step 2, and that its commit is on GitHub's `main`. Nothing else starts before that. |
   | `check` | Runs `task check` and the tests on Windows, with [check.yml](../../.github/workflows/check.yml), as for a push. |
   | `build` | [Builds everything](#1-build-the-programs). Then it starts the built hub once and compares its version and its two addresses. |
   | `sign` | Waits for the owner's approval, once all of the above is green. Then it [signs the manifest](#4-sign-the-manifest). |
   | `verify` | Checks the signature. |
   | `publish` | [Publishes](#5-publish-to-the-distribution-point): the images, then the release with its files, and last the tag `latest`. |

   Nothing is published before the approval. Anyone signed in to GitHub can download the run's files, though, which are kept for 35 days. They are unsigned, so no hub or agent takes them.

8. **The owner reads the run's page and approves.** It shows the version, the commit and the text of the release's page. Compare them with what the OK was for. Then press **Review deployments**, choose `release`, and press **Approve and deploy**, or **Reject**. GitHub waits for this for at most 30 days.
9. **Afterwards, the orchestrator looks at the result:**
   - The run is green to its end.
   - The release's page has the right text, and the highest version without a hyphen is marked as the latest release.
   - The published release passes the check from outside, which uses no account. Run it in the source code of that release, since it compares the release with that: with the keys in `trusted-keys.json`, with `deploy/compose.yaml` and with the instructions in [Installing the hub](../installing-the-hub.md):

     ```sh
     git switch --detach "v$VERSION"
     task published-release-check VERSION="$VERSION"
     git switch -
     ```

     A version older than this command is checked from `main` instead, as long as `trusted-keys.json` has its key there and `deploy/compose.yaml` hasn't changed since.

     It builds the UI by itself, checks the page's files and marks, the signature, the programs and both images, and starts a hub with the published `compose.yaml` and an agent, in containers. It says what it found in a line for each, with "WRONG" for what isn't as it should be. If the hub or the agent can't even be started, it can also end with the error alone. For a copy of Elohim, add `REPOSITORY=<owner>/<name>`.
10. **`task upgrade-check` starts from the new release:** the orchestrator sets `publishedVersion` to it on `main`, and runs the task once.
11. **[The packages are updated](#6-after-the-release-update-the-packages).**

## After a failure

**Repeat only the jobs that failed:** on the run's page, open **Re-run jobs** and choose **Re-run failed jobs**. GitHub also repeats the jobs that depend on them, and allows this only within 30 days of the run's start.

**Never choose "Re-run all jobs" once the job `build` has succeeded.** It builds again, and the new files can differ from the first ones. If an image or the release of the first build is public already, the job `publish` refuses the new ones, and the version can't be finished.

| What happened | What to do |
|---|---|
| **Before the approval:** a cause outside our code, such as a lost connection | Repeat the failed jobs. |
| **Before the approval:** a fault of ours | Fix it on `main` and take [the next number](#taking-the-next-number). |
| **The approval was rejected or forgotten** | Take the next number. After a rejection by mistake, try to repeat the failed jobs first. Whether GitHub then asks again hasn't been tried yet. |
| **The job `sign` failed:** a secret on GitHub is missing or wrong | Nothing is public yet. The owner enters [both secrets](#githubs-settings) again, [copied with care](#copying-a-secret), and repeats the failed jobs, which needs another approval. |
| **The job `verify` failed:** the secrets on GitHub are of another key than the one that is meant to sign | Nothing is public yet. The owner enters [both secrets](#githubs-settings) again, [copied with care](#copying-a-secret). Then, on the run's page under "Jobs", press the re-run icon beside `sign`. GitHub repeats the jobs that depend on it too, and needs another approval. **Re-run failed jobs** would only check the same signature again. |
| **The job `verify` failed:** `trusted-keys.json` doesn't list the key that is meant to sign | Nothing is public yet. Correct the list on `main` and take the next number, since the tag has the old list. |
| **The job `publish` failed** | An image, or even the release, may be public already. Repeat the failed jobs. They go on with the same files from what is there, without another approval. |
| **The job `publish` says that the images can't be fetched without an account** | Make [both packages public](#githubs-settings), then repeat the failed jobs. |
| **The script or the workflow itself is wrong** | Repeating doesn't help, since the tag has the same script. Take the next number. |

### Taking the next number

Each number is used once, and some may be missing from the list of releases. The heading in `CHANGELOG.md` gets the new number, and everything starts again [at the first step](#from-the-text-to-the-release). The old tag stays.

If the job `publish` had begun, a draft of the old release may be left over, which only the owner sees. The owner deletes it: open **Releases** on the repository's page, press the button "Delete" beside the draft, and then **Delete this release**. Images that were uploaded stay. Nothing points to them.

## A bad release

**A published release is never changed or deleted.** A hub on that version needs its files to add and update machines. Instead:

1. **The owner puts a warning at the top of its page:** under **Releases**, press the button "Edit" beside it, write what is wrong and what users should do, and press **Update release**. The files and the tag can't be changed any more, but the text can.
2. **`task upgrade-check` starts from the release before it again:** the orchestrator sets `publishedVersion` back. That isn't possible for `v0.1.0-beta.2`: the test needs a release that can back up and restore, and `v0.1.0-alpha.1` can't. Then the constant stays. If the test fails because of what is wrong with that release, or if the release does harm and mustn't be run at all, the owner decides whether the next version goes out without this test.
3. **The next version fixes it.** Until then, `latest` stays where it is, since an older hub may refuse the newer database.

### If it does harm by being available

For example because malicious code or a secret got into it. Then the owner deletes it at once, on GitHub's website:

1. **Note the digests of the images,** as long as they are there. Each image has a digest of its own, and the command lists more: one for each platform, and one for each entry shown as `unknown/unknown`, with what the builder says about how it built a platform's image:

   ```sh
   docker buildx imagetools inspect "ghcr.io/<owner>/elohim-hub:v$VERSION"
   docker buildx imagetools inspect "ghcr.io/<owner>/elohim-agent:v$VERSION"
   ```

2. **Delete the release:** open **Releases** on the repository's page, press the button "Delete" beside it, and then **Delete this release**.
3. **Delete the hub's image:** on your profile, open **Packages** and `elohim-hub`, and press **View and manage all versions**. At the version with the tag `v<version>`, open the menu "…", choose **Delete version**, type the package's name, and press **I understand the consequences, delete this version**. Then do the same with every version without a tag whose digest the command listed, those shown as `unknown/unknown` included. They could still be fetched by their digests otherwise.
4. **Delete the agent's image** in the same way, in `elohim-agent`.
5. **Delete the run's files:** under **Actions**, open the release's run, and remove everything under "Artifacts". They are the same files. If the run has more than one attempt, do this for each: the menu **Latest**, to the right of the run's name, shows the earlier ones. Don't repeat any job of that run.

GitHub [refuses to delete](https://docs.github.com/en/packages/learn-github-packages/deleting-and-restoring-a-package) a version of a public package that was downloaded more than 5,000 times. Then its [support](https://support.github.com/) has to do it.

**The tag stays,** and the rule that protects it isn't in the way: a release can be deleted without its tag. The source is on `main` anyway, and GitHub [never allows the tag's name again](https://docs.github.com/en/code-security/concepts/supply-chain-security/immutable-releases). If the tag itself has to go, set the [tag ruleset](#githubs-settings) to **Disabled**, delete the tag, and set the ruleset to **Active** again.

**What happens then:**

- **`latest`** leads nowhere if it was on that version, since it is a second tag of the same image. Whoever installs or updates with it, or with that version's `compose.yaml`, gets an error. That is better than getting the harmful version.
- **New installations** should get the release before it, until the fixed one is out, or none if there is none. Look where [the link to the newest release](https://github.com/joshuareeves/elohim/releases/latest) leads now.
- **Hubs that run that version** keep running. They can't add or update machines before they have the fixed version.

**The fixed version follows as soon as it's ready.** It moves `latest` again. Its text in the change list says under `### Before you update` what was wrong and what users of the harmful version should do, so that it stands at the top of its page. A secret that got out is replaced as well: deleting doesn't take it back. If whoever was behind it may have got into the GitHub account or at the signing key, the key is replaced too, [as after a leak](#if-the-key-leaks). Otherwise it stays. Deleting a release doesn't make its signature invalid.

## Steps

What the workflow's jobs do, in detail.

**One script does steps 1 to 3,** [tools/build-release.sh](../../tools/build-release.sh), here and in the workflow. The integration tests of `cmd/elohim-hub` run it too, and start hubs from what it makes:

```sh
tools/build-release.sh --version "$VERSION" --repository <owner>/elohim --output dist
```

- **It publishes nothing** and reads no key. Everything is in the folder `dist`, which must not exist yet.
- **The repository** is the one on GitHub that the release is for. The addresses of its files and images come from it.
- **It checks the version and the addresses first,** before one of them gets into a command.
- **The machine needs** Go, Node and Task (`tools/install.sh`), `jq`, and a Docker that keeps its images in the [containerd image store](https://docs.docker.com/engine/storage/containerd/). Any other can't write an image for several platforms into a file, and the script stops and says so.

### 1. Build the programs

| Folder | What is in it |
|---|---|
| `dist/binaries` | The agent's three programs, and nothing else. The file names are fixed: `elohim-agent-<os>-<architecture>`, plus `.exe` on Windows. |
| `dist/hub` | The hub's programs for `linux/amd64` and `linux/arm64`, with the web UI in them, which is built first. |

All of them have the version. The hub also gets two addresses, so that it knows both without a visit to Settings. They are the defaults of its [first two settings](#layout-at-the-distribution-point):

- the release files: `https://github.com/<owner>/elohim/releases/download`;
- the agent's image: `ghcr.io/<owner>/elohim-agent`, with the owner in lower case, since an image's name can't have capitals.

### 2. Build the images

`dist/agent-image.tar` and `dist/hub-image.tar` hold one image each, for `linux/amd64` and `linux/arm64`, as an archive in OCI's format. They are uploaded only after the approval (step 5), with their digests unchanged.

Both are made from the programs of step 1, copied as they are, so the agent's holds the same files whose hashes the manifest lists.

### 3. Write the manifest, compose.yaml and the page

The script does this with `elohim-release`, whose commands work by themselves too:

| Command | What it writes |
|---|---|
| `elohim-release addresses` | Nothing in `dist`. It prints the addresses of the release files and of both images, one per line. It refuses a version, server, repository or registry that can't be in them. The script runs it first. |
| `elohim-release manifest` | `dist/manifest.json`. It hashes the agent's three programs itself, and refuses a folder with one missing or any other file in it. The same inputs give the same bytes. |
| `elohim-release compose` | `dist/compose.yaml`, from `deploy/compose.yaml` and the manifest. It refuses to leave a placeholder in it. |
| `elohim-release page` | `dist/page.md`, the text of the release's page, from `CHANGELOG.md` and the finished `compose.yaml`. A version with a hyphen is a pre-release, and its page says so at the top. |

This is the last step of the job `build`.

### 4. Sign the manifest

In the job `sign`, which has the key and runs nothing from this repo: only a pinned `minisign` (ARCHITECTURE §15), whose version and SHA-256 are in `release.yml`. It gets nothing but the manifest from the build, and hands on nothing but the signature.

```sh
printf '%s\n' "$MINISIGN_PASSWORD" |
  minisign -S -s /dev/fd/3 -m signed/manifest.json 3< <(printf '%s\n' "$MINISIGN_SECRET_KEY")
```

The key comes through a pipe, so it's never in a file. This needs `bash`.

This writes `signed/manifest.json.minisig`. Rules:

- **Never pass `-l`.** Hubs and agents accept only minisign's default prehashed signature and reject the legacy kind.
- **Sign the file as written.** Any change to `manifest.json` after signing, even a line ending, makes it fail.
- The trusted comment is verified but not read by Elohim; minisign's default is fine.

The job `verify` checks it before anything is published, with the hub's own code, the keys in `trusted-keys.json` and the version:

```sh
go run ./cmd/elohim-release verify --version "$VERSION" --manifest signed/manifest.json --signature signed/manifest.json.minisig
```

### 5. Publish to the distribution point

One script does this too, [tools/publish-release.sh](../../tools/publish-release.sh), in the job `publish` and only there. Two runs never publish at the same time.

```sh
tools/publish-release.sh --version "$VERSION" --repository <owner>/elohim --folder dist
```

`dist` is the folder from step 3, with the signature in it. The script goes in this order:

1. **It compares the files with the manifest,** which is all that the signature covers: the three programs' SHA-256 and the digests of both images.
2. **It looks at what is published already.** An image that is there under this version with another digest stops it, and so does any unclear answer from the registry.
3. **It uploads both images** exactly as they are in the archives, with `skopeo copy --all --preserve-digests`, as `ghcr.io/<owner>/elohim-agent:v<version>` and `elohim-hub:v<version>`.
4. **It fetches both without an account,** for all platforms. If that fails because [the packages aren't public](#githubs-settings), it stops and says what to do on GitHub.
5. **It collects the files in a draft,** `gh release create --draft`: `compose.yaml`, the three programs, `manifest.json` and `manifest.json.minisig`, with `page.md` as the text. A draft left over from an earlier try is deleted first.
6. **It publishes the draft.** A version with a hyphen is marked as a pre-release.
7. **It moves the tag `latest`** of the hub's image, and GitHub marks the release as the newest. Both happen only for a version without a hyphen that is higher than every release so far.

**After any failure the job can be [repeated](#after-a-failure):** it goes on from what is there. If the version is published already with the same files, only `latest` is left to do. With other files, it refuses.

The `v<version>` tag is for people. The hub never uses a tag: it pulls `<agent image repository>@<digest>` with the digest from the manifest.

### 6. After the release: update the packages

By hand and all together, right after each release, so that the new versions are in use for a while before the next one. Dependabot opens no pull requests for this: many updates also need new generated code or new screenshots, which it can't make. It only opens one for a Go or npm package with a known vulnerability.

**Go packages,** and the tools listed in `go.mod`:

```sh
go get $(go list -m -u -f '{{if not .Indirect}}{{with .Update}}{{.Path}}@{{.Version}}{{end}}{{end}}' all)
go get tool
go mod tidy
```

- If the first command says `no package to get in current directory`, there is nothing new.
- **Don't use `go get -u`.** It also raises the packages that ours depend on, to versions they weren't tested with. `modernc.org/sqlite`, for example, asks to be used with the version of `modernc.org/libc` in its own `go.mod`.
- **A new major version** of a Go package has another path from v2 on (`goose/v3` becomes `goose/v4`), so these commands don't find it. Look for one on the package's page.
- **Leave out versions that are younger than 3 days,** for the same reason as with npm below. Go has no setting for that. This lists every one that is in use now, and nothing if there is none:
  ```sh
  go list -m -f '{{with .Time}}{{.Format "2006-01-02"}} {{$.Path}} {{$.Version}}{{end}}' all | awk -v day="$(date -u -d '3 days ago' +%F)" '$1 >= day'
  ```
  Put each back to the version before, with `go get <package>@<version>`, unless it's a security fix, and run the command again. Do that before anything is built, since `go get` itself runs no code of a package.

**npm packages:**

```sh
cd web
npm update
npm install --save-dev --save-exact @playwright/test@latest @axe-core/playwright@latest
npm outdated
```

`npm update` stays within the ranges in `package.json`, and the second command updates the two packages that have a fixed version there. `npm outdated` then lists what is left: versions that those ranges don't allow. Mostly these are new major versions, but `package.json` holds some packages closer: `typescript` is `~6.0.3`, for example, which doesn't allow a 6.1 either. Take them one at a time, with `npm install <package>@latest`, after reading what changed. That puts a `^` before the version in `package.json`, so put back what was there. npm refuses one that another package says it doesn't support yet: that one has to wait. The packages under `overrides` in `package.json` aren't listed, so look those up too.

- **npm takes no version that is younger than 3 days,** neither of our packages nor of those that they need. The setting is in `web/.npmrc`. A version that somebody has slipped something into is usually found within that time. npm takes the newest version that is old enough instead, and doesn't say so. The younger one waits for the next round.
- **A security fix doesn't have to wait.** Read what changed, and then let that one package through, on the command line and not in `web/.npmrc`:
  ```sh
  npm install <package>@<version> --min-release-age-exclude=<package>   # one that package.json names
  npm update <package> --min-release-age-exclude=<package>              # one that only other packages need
  ```
  If npm then finds no matching version of another package, the fix needs a new version of that one too. Add the option a second time, with its name. Afterwards look up the version in `web/package-lock.json`: `npm update` doesn't say so if it kept the old one, which happens when the package that needs it doesn't allow the new one.
- **Until such a fix is 3 days old, `npm update` needs the same option.** Without it, npm goes back to the older version or stops with an error. The same goes for a security fix from a pull request of Dependabot's: it doesn't wait 3 days with those.

**Then make anew what depends on them,** and check everything:

```sh
cd ..
task generate
task e2e-update
git status
task check
```

`task e2e-update` writes new screenshots where the pages look different, mostly because of new browsers. Look at each one that `git status` lists before you commit it.

**Nothing reports a new version of these,** so look for them at the same time:

- **The tools of `task check`,** Go and Node among them, in `tools/versions.env`. A download's SHA-256 changes together with its version. Afterwards everybody has to install the new ones: `task check` stops at any other version. Leave out versions that are younger than 3 days here too, and in Semgrep's packages below, unless it's a security fix.
- **Semgrep and its packages,** in `tools/semgrep.hashes`. The top of that file says how it's made.
- **The image that the public authorities' certificates in the hub's image come from,** `buildpack-deps:trixie-curl` in `deploy/hub.Dockerfile`. The hub checks with them the server that it fetches releases from. With an old image, it goes on trusting authorities that have been dropped since. This prints the digest that a tag has now: `docker buildx imagetools inspect buildpack-deps:trixie-curl`.
- **The images that the integration tests use,** in `internal/shared/containertest/*.Dockerfile`, with the same command.
- **GitHub's runners,** which `.github/workflows/check.yml` and `release.yml` name by version (`ubuntu-26.04`, `windows-2025`).
- **`minisign`,** in `.github/workflows/release.yml`, with the SHA-256 of its download. From 2.0 on, a new key is of another kind unless asked for otherwise, and Elohim accepts only Ed25519.

### An update because of a vulnerability

`task check` finds known vulnerabilities in what we use, before each push and in its weekly run on GitHub. It only looks at the source code, though, and not at the published version. So whenever something is updated because of a vulnerability, it matters where that is used:

- **In the published programs:** Go itself, a Go package of the hub or the agent, or an npm package of the UI. As soon as the fix is on `main`, the orchestrator asks the owner whether a new version goes out right away. The owner hears what the vulnerability allows, whether our code reaches it, and a recommendation.
- **Anywhere else,** such as in a linter: the orchestrator tells the owner why no new version is needed.

## Layout at the distribution point

A hub has two settings for where releases live, and one for where their files may be redirected to, all in Settings → Agent distribution. Under the first two, a release looks like this:

```
<release files URL>/v<version>/manifest.json
<release files URL>/v<version>/manifest.json.minisig
<release files URL>/v<version>/elohim-agent-linux-amd64
<release files URL>/v<version>/elohim-agent-linux-arm64
<release files URL>/v<version>/elohim-agent-windows-amd64.exe

<agent image repository>@sha256:<digest from the manifest>
```

| Setting | Reference deployment (GitHub) |
|---|---|
| Release files URL (HTTPS only) | `https://github.com/<owner>/elohim/releases/download` |
| Agent image repository (no tag, no digest) | `ghcr.io/<owner>/elohim-agent` |
| Redirect servers (at most 10, each a host with an optional port) | `release-assets.githubusercontent.com`, the default |

The hub, native agents and the install commands for Linux and Windows follow a redirect of a release file only to the server of the release files URL or to a redirect server. If GitHub moves its files to another server, fetches fail with the reason `redirectRefused` until that one is on the list. An install command has the list as it was when it was made.

The first two values are also the defaults of a release build, for the repository that it was built in (step 1), so nobody has to enter them. A build from source has no defaults for these two, and contacts nobody by itself.

Step 5 produces exactly this layout. Any HTTPS server and OCI registry that serve the same paths work, such as a lab's own.

## The signing key

There is one key, which the owner makes. Nobody else sees its secret half or its password, the orchestrator included.

- **The secret half,** a file that is encrypted with the password, and the password are in two places: in the owner's password manager, and as two secrets of the environment `release` on GitHub, which doesn't show them again.
- **The public half** is compiled into the hub and the agent from [`internal/shared/release/trusted-keys.json`](../../internal/shared/release/trusted-keys.json). Each entry has the `algorithm` (`ed25519`) and `publicKey`, the second line of the public key file. There's no runtime setting.
- **Test keys never go in that file.** `task check` fails if it lists a key from any `testdata` folder.

### Copying a secret

The key and its password go through Windows' clipboard. Whenever you copy one of them:

- **Before the first copy,** in Windows' settings, under **System → Clipboard**, turn off the clipboard history and its sync with other devices. Otherwise Windows keeps a list of what was copied, and the sync sends it to Microsoft.
- **After the last paste,** there, press **Clear** at "Clear clipboard data", and copy any other text. Then turn on again what you turned off.

### Making the key

For the owner, on their own PC, in a Linux terminal (Debian in WSL). On the PC, the key file is only in a folder that is in memory. WSL's memory belongs to Windows, though, which can write it to its own disk, above all when it hibernates, so don't let the PC sleep or hibernate before you're through step 10. No command has anything secret in it: the password and the key are pasted where a program asks for them. Run each block by itself.

1. **Prepare Windows' clipboard,** as [before the first copy](#copying-a-secret).
2. **Make an entry in the password manager,** with a new password of 40 random letters and digits, on one line. The entry also needs a field that keeps several lines, such as a note.
3. **Open a new terminal window and prepare it.** The first command has to say `minisign 0.12`. `sudo apt install minisign` installs that version on Debian 13 (trixie). Debian 12 has 0.11, which hasn't been tried. For 2.0 or later, see the note below these steps.

   ```sh
   minisign -v                                         # shows the version
   sudo swapoff -a                                     # keeps Linux from moving memory to the disk, until WSL's next start
   unset HISTFILE                                      # this window's commands aren't saved
   keyFolder=$(mktemp -d /dev/shm/elohim-key.XXXXXX)   # makes a folder in memory that only you can open
   cd "$keyFolder"
   ```

4. **Make the key.** The command asks for the password twice and shows nothing while you paste it.

   ```sh
   minisign -G -p elohim.pub -s elohim.key             # writes the public half and the secret half
   ```

5. **Store the secret half.** This copies the file to Windows' clipboard. Paste it into the entry's note, both lines, and save the entry.

   ```sh
   /mnt/c/Windows/System32/clip.exe < elohim.key
   ```

6. **Check the stored copy, not the original.** Close the entry, open it again, and copy the note from there. This command writes what you paste into a new file. Paste, press Enter, and then Ctrl+D:

   ```sh
   cat > copy.key
   ```

   Then copy the password from the entry. This command waits for it and shows nothing. Paste it and press Enter:

   ```sh
   read -rs MINISIGN_PASSWORD
   ```

   Now sign a test file with both, just as the workflow does, and check the signature with the public half:

   ```sh
   MINISIGN_SECRET_KEY=$(cat copy.key)                 # reads the copy into a variable
   echo test > test.txt
   printf '%s\n' "$MINISIGN_PASSWORD" |
     minisign -S -s /dev/fd/3 -m test.txt 3< <(printf '%s\n' "$MINISIGN_SECRET_KEY")
   minisign -V -p elohim.pub -m test.txt
   ```

   The last command has to say `Signature and comment signature verified`. If it doesn't, correct the entry and repeat this step. **Don't go on before it works.**

7. **Give the orchestrator the public half,** which is no secret. This shows it, one line that begins with `RW`:

   ```sh
   tail -n 1 elohim.pub
   ```

8. **Delete the files and close the window.** Do this too if you stop halfway.

   ```sh
   cd
   rm -r "$keyFolder"
   exit
   ```

9. **Enter the two secrets on GitHub,** copied from the password manager, as [below](#githubs-settings).
10. **Clean up the clipboard,** as [after the last paste](#copying-a-secret).

The orchestrator puts the public half into `trusted-keys.json`. Whether GitHub has the secrets right shows with the next release: if not, it stops before anything is public.

**With minisign 2.0 or later,** step 4 is `minisign -G -E -p elohim.pub -s elohim.key`. Without `-E`, it makes [a key of another kind](https://github.com/jedisct1/minisign/releases/tag/2.0.0), which Elohim doesn't accept.

### If a copy is lost

Nothing breaks, whichever of the two places it was in. The same goes if only the key file or only the password is gone. The key is replaced over two releases, so that every agent knows the new key before a release is signed with it:

1. If GitHub's copy is the lost one, the owner first enters the one from the password manager [there](#githubs-settings) again, [copied with care](#copying-a-secret).
2. The owner [makes a new key](#making-the-key), in an entry of its own, but leaves GitHub's secrets as they are for now, so without step 9. The old entry stays.
3. **The first release** lists both keys in `trusted-keys.json` and is still signed with the old one.
4. Once it's published, the owner replaces [both secrets on GitHub](#githubs-settings) with those of the new key, [copied with care](#copying-a-secret).
5. **The second release** is signed with the new key. Its text in the change list says under `### Before you update` that the hub and all agents have to be on the first one before. Later versions repeat that as long as older agents may be in use.
6. Once no hub or agent in use is older than the first release, the old key is removed from `trusted-keys.json` and from the password manager.

An agent that missed the first release refuses the second one. It has to be [installed again](../updating-agents.md#if-the-agent-doesnt-come-back) by hand.

### If both copies are lost

The owner [makes a new key](#making-the-key) and enters it on GitHub. In `trusted-keys.json`, it takes the place of the old one. The hub is updated by hand as usual, but all agents refuse the release, so each has to be installed again by hand. The release says so under `### Before you update`.

### If the key leaks

It's replaced at once, as after a lost copy, with two differences:

- The two releases come one right after the other.
- The second one no longer lists the old key.

The leaked key alone reaches no machine: agents update only when their hub tells them to, so an attacker would also need the hub or the GitHub account. If the key may have leaked from GitHub, secure the account first.

## GitHub's settings

The owner makes these once, on GitHub's website, under **Settings** on the repository's page.

**The environment `release`** has to be there before the first tag. If it's missing, GitHub makes one by itself that asks nobody.

1. Under **Environments**, press **New environment**, enter `release`, and press **Configure environment**.
2. Select **Required reviewers** and add yourself. Leave **Prevent self-review** off: the tag is pushed with your account, and you approve it.
3. Turn off **Allow administrators to bypass configured protection rules**, and press **Save protection rules**.
4. For the deployment branches and tags, choose **Selected branches and tags**. Press **Add deployment branch or tag rule**, choose the type **Tag**, enter `v*`, and press **Add rule**. There must be no other rule.
5. Under **Environment secrets**, add these two, [copied with care](#copying-a-secret). They don't belong in the repository's own secrets, which every workflow could read.

   | Name | Value |
   |---|---|
   | `MINISIGN_SECRET_KEY` | The whole key file, both lines |
   | `MINISIGN_PASSWORD` | The password, one line without a line break |

**Version tags can't be moved or deleted:**

1. Under **Rulesets**, press **New ruleset** and **New tag ruleset**. Give it a name, and set its status to **Active**.
2. Leave the list of those who may bypass it empty.
3. Add a target with the pattern `v*`.
4. Select **Restrict updates** and **Restrict deletions**. Leave **Restrict creations** off, since no tag could be pushed otherwise. Press **Create**.

**Published releases can't be changed:** under **General**, in the section "Releases", **Enable release immutability** is selected. It has been on since 2026-12-25.

**The two image packages are public.** They are there only after the first upload. If they start out private, the job `publish` stops before the release appears and names them:

1. Open `https://github.com/<owner>?tab=packages`, and there each package that the job names.
2. Under **Package settings**, at the bottom, choose **Change visibility** and **Public**. This can't be undone.
3. On the run's page, choose **Re-run failed jobs**. It goes on from there, without another approval.
