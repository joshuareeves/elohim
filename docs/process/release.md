# Cutting a release

How a release is built, signed and published. The design and its reasons are in [ARCHITECTURE §14 and §15](../ARCHITECTURE.md#14-technology-stack) and the spec [m1/release-manifest](../specs/m1/release-manifest.md).

> **Status:** the workflow [release.yml](../../.github/workflows/release.yml) does steps 1 to 5 once a version tag is pushed. The real signing key doesn't exist yet (pre-production infrastructure). Until it's added to `trusted-keys.json`, builds trust no key, no release verifies, and the workflow stops at its first job. Step 6 is always done by hand.

> **What the workflow does,** job by job:
>
> | Job | What it does |
> |---|---|
> | `start` | Checks the tag as below, and that its commit is on GitHub's `main`. Nothing else starts before that. |
> | `check` | Runs `task check` and the tests on Windows, with [check.yml](../../.github/workflows/check.yml), as for a push. |
> | `build` | Steps 1 to 3. Then it starts the built hub once and compares its version and its two addresses. The run's page shows the version, the commit and the text of the release's page. |
> | `sign` | Waits for the owner's approval, once all of the above is green. Then step 4. |
> | `verify` | Checks the signature, the end of step 4. |
> | `publish` | Step 5. |
>
> The run keeps its files for 35 days.

## What a release is

One tag `vX.Y.Z` on `main` gives one release, with every part at that version:

| Artifact | Where it goes |
|---|---|
| Agent binaries for `linux/amd64`, `linux/arm64` and `windows/amd64` | release files |
| `manifest.json` and `manifest.json.minisig` | release files |
| `compose.yaml`, with which users run the hub: `deploy/compose.yaml` with the owner, the version and the digest of the hub's image filled in | release files |
| Multi-arch agent image | image registry |
| Multi-arch hub image | image registry |

The **manifest** lists each agent binary's SHA-256 and each image's index digest. It is signed with [minisign](https://jedisct1.github.io/minisign/). A hub fetches the manifest for its own version, verifies it with the keys compiled into it, and from then on pins every install and update to those hashes. Agents verify the manifest again before installing an update.

The `elohim` CLI isn't released yet: so far it only prints its version. It will be once it can do something, which is planned with SSH in M6.

## Steps

`VERSION` is the tag without its `v` (`0.3.0` for the tag `v0.3.0`). The manifest holds that bare version; paths and image tags add the `v` back.

```sh
VERSION=0.3.0
```

**First, write what is new** into [CHANGELOG.md](../../CHANGELOG.md), whose beginning says in which form. Then check that a release can be built from the tag:

```sh
go run ./cmd/elohim-release check --tag "v$VERSION" --change-list CHANGELOG.md
```

It stops, and says why, if the tag isn't a valid version, if the change list has no text for it, or if `trusted-keys.json` lists no key.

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

This is the last step of the **build job**.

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
4. **It fetches both without an account,** for all platforms. If that fails because the packages aren't public, it stops and says what to do on GitHub.
5. **It collects the files in a draft,** `gh release create --draft`: `compose.yaml`, the three programs, `manifest.json` and `manifest.json.minisig`, with `page.md` as the text. A draft left over from an earlier try is deleted first.
6. **It publishes the draft.** A version with a hyphen is marked as a pre-release.
7. **It moves the tag `latest`** of the hub's image, and GitHub marks the release as the newest. Both happen only for a version without a hyphen that is higher than every release so far.

**After any failure the job can be repeated,** with "Re-run failed jobs": it goes on from what is there. If the version is published already with the same files, only `latest` is left to do. With other files, it refuses.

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

- **The tools of `task check`,** Go and Node among them, in `tools/versions.env`. A download's SHA-256 changes together with its version. Afterwards everybody has to install the new ones: `task check` stops at any other version.
- **Semgrep and its packages,** in `tools/semgrep.hashes`. The top of that file says how it's made.
- **The image that the public authorities' certificates in the hub's image come from,** `buildpack-deps:trixie-curl` in `deploy/hub.Dockerfile`. The hub checks with them the server that it fetches releases from. With an old image, it goes on trusting authorities that have been dropped since. This prints the digest that a tag has now: `docker buildx imagetools inspect buildpack-deps:trixie-curl`.
- **The images that the integration tests use,** in `internal/shared/containertest/*.Dockerfile`, with the same command.
- **GitHub's runners,** which `.github/workflows/check.yml` and `release.yml` name by version (`ubuntu-26.04`, `windows-2025`).
- **`minisign`,** in `.github/workflows/release.yml`, with the SHA-256 of its download. From 2.0 on, a new key is of another kind unless asked for otherwise, and Elohim accepts only Ed25519.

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

- **Trusted keys** are compiled into the hub and the agent from [`internal/shared/release/trusted-keys.json`](../../internal/shared/release/trusted-keys.json). Each entry has the `algorithm` (`ed25519`) and `publicKey`, the base64 line of the minisign public key file. There's no runtime setting.
- **Creating the key** (once, pre-production): `minisign -G`, with a password. The secret key file and its password become secrets of the protected `release` environment in GitHub Actions; an encrypted offline backup is kept. The public key line goes into `trusted-keys.json`.
- **Rotating:** one release adds the new key beside the old one and is still signed with the old key. The next release is signed with the new key. Remove the old key once no hub or agent in use predates the first of those releases.
- **Test keys never go in that file.** `task check` fails if it lists a key from any `testdata` folder.
