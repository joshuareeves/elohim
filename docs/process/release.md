# Cutting a release

How a release is built, signed and published. The design and its reasons are in [ARCHITECTURE §14 and §15](../ARCHITECTURE.md#14-technology-stack) and the spec [m1/release-manifest](../specs/m1/release-manifest.md).

> **Status:** the CI release workflow and the real signing key don't exist yet (pre-production infrastructure). Until the key is added to `trusted-keys.json`, builds trust no key and no release verifies. Steps 1 to 5 are what the workflow will run, and they work by hand against a test registry. Step 6 is always done by hand.

> **For the workflow:** it runs `task check` first, so it has to prepare the machine as [check.yml](../../.github/workflows/check.yml) does:
>
> - the whole git history, since `gitleaks` refuses a shallow clone;
> - the tools (`tools/install.sh`), the browsers' system libraries, and the setting that allows user namespaces;
> - a local branch `main`, with which `api/proto` is compared. A checkout of a tag doesn't have it: `git fetch origin main:main`.

## What a release is

One tag `vX.Y.Z` on `main` gives one release, with every part at that version:

| Artifact | Where it goes |
|---|---|
| Agent binaries for `linux/amd64`, `linux/arm64` and `windows/amd64` | release files |
| `manifest.json` and `manifest.json.minisig` | release files |
| `compose.yaml`, with which users run the hub: `deploy/compose.yaml` with the owner, the version and the digest of the hub's image filled in | release files (filled in and added by `m2/release-workflow`) |
| Multi-arch agent image | image registry |
| Multi-arch hub image | image registry |

The **manifest** lists each agent binary's SHA-256 and each image's index digest. It is signed with [minisign](https://jedisct1.github.io/minisign/). A hub fetches the manifest for its own version, verifies it with the keys compiled into it, and from then on pins every install and update to those hashes. Agents verify the manifest again before installing an update.

The `elohim` CLI isn't in the manifest yet, so it's released unsigned.

## Steps

`VERSION` is the tag without its `v` (`0.3.0` for the tag `v0.3.0`). The manifest holds that bare version; paths and image tags add the `v` back.

```sh
VERSION=0.3.0
```

### 1. Build the programs

The agent's go into a folder that holds nothing else:

```sh
mkdir -p dist/binaries
LDFLAGS="-X elohim/internal/shared/version.number=v$VERSION"
CGO_ENABLED=0 GOOS=linux   GOARCH=amd64 go build -trimpath -ldflags "$LDFLAGS" -o dist/binaries/elohim-agent-linux-amd64       ./cmd/elohim-agent
CGO_ENABLED=0 GOOS=linux   GOARCH=arm64 go build -trimpath -ldflags "$LDFLAGS" -o dist/binaries/elohim-agent-linux-arm64       ./cmd/elohim-agent
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "$LDFLAGS" -o dist/binaries/elohim-agent-windows-amd64.exe ./cmd/elohim-agent
```

The file names are fixed: `elohim-agent-<os>-<architecture>`, plus `.exe` on Windows.

The hub also gets the address of the release files and that of the agent's image, so that it knows both without a visit to Settings. They are the defaults of its [first two settings](#layout-at-the-distribution-point). `<owner>` is written in lower case in the image's address:

```sh
RELEASE_FILES_URL=https://github.com/<owner>/elohim/releases/download
AGENT_IMAGE=ghcr.io/<owner>/elohim-agent
```

With only one of the two, or with one that Settings would refuse, the hub doesn't start. With neither, its settings have no default.

The hub embeds the web UI, so that is built first:

```sh
task web-build
```

The hub's programs have a folder of their own, since step 3 refuses anything else beside the agent's:

```sh
mkdir -p dist/hub
LDFLAGS="-X elohim/internal/shared/version.number=v$VERSION"
LDFLAGS="$LDFLAGS -X elohim/internal/hub/settings.builtInReleaseFilesURL=$RELEASE_FILES_URL"
LDFLAGS="$LDFLAGS -X elohim/internal/hub/settings.builtInAgentImageRepository=$AGENT_IMAGE"
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$LDFLAGS" -o dist/hub/elohim-hub-linux-amd64 ./cmd/elohim-hub
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$LDFLAGS" -o dist/hub/elohim-hub-linux-arm64 ./cmd/elohim-hub
```

### 2. Build and push the images

Each image is pushed for `linux/amd64` and `linux/arm64` under one tag. `--metadata-file` records the digest of the image index, which is what the manifest pins.

`AGENT_IMAGE` is the one that the hub was built with in step 1.

```sh
docker buildx build --platform linux/amd64,linux/arm64 \
  --file deploy/agent.Dockerfile --tag "$AGENT_IMAGE:v$VERSION" --push --metadata-file dist/agent-image.json dist/binaries
AGENT_IMAGE_DIGEST=$(jq -r '."containerimage.digest"' dist/agent-image.json)
```

```sh
HUB_IMAGE=ghcr.io/<owner>/elohim-hub
docker buildx build --platform linux/amd64,linux/arm64 \
  --file deploy/hub.Dockerfile --tag "$HUB_IMAGE:v$VERSION" --push --metadata-file dist/hub-image.json dist/hub
HUB_IMAGE_DIGEST=$(jq -r '."containerimage.digest"' dist/hub-image.json)
```

The `v<version>` tag is for people. The hub never uses a tag: it pulls `<agent image repository>@<digest>` with the digest from the manifest.

Both images are made from the programs of step 1, copied as they are, so the agent's holds the same files whose hashes the manifest lists. The commands for the hub are run from this page by the integration tests of `cmd/elohim-hub`.

### 3. Write the manifest

```sh
go run ./cmd/elohim-release manifest \
  --version "$VERSION" \
  --binaries dist/binaries \
  --agent-image-digest "$AGENT_IMAGE_DIGEST" \
  --hub-image-digest "$HUB_IMAGE_DIGEST" \
  --output dist/manifest.json
```

`elohim-release manifest` hashes the three binaries itself and refuses a folder with a binary missing or any other file in it. The same inputs give the same bytes. It reads no key. This is the last step of the **build job**.

### 4. Sign the manifest

In the **signing job**, which has the key and runs nothing from this repo: only a pinned `minisign` (ARCHITECTURE §15).

```sh
minisign -S -s "$MINISIGN_SECRET_KEY_FILE" -m dist/manifest.json
```

This writes `dist/manifest.json.minisig`. Rules:

- **Never pass `-l`.** Hubs and agents accept only minisign's default prehashed signature and reject the legacy kind.
- **Sign the file as written.** Any change to `manifest.json` after signing, even a line ending, makes it fail.
- The trusted comment is verified but not read by Elohim; minisign's default is fine.

Check it before publishing, with the public key of a key listed in `trusted-keys.json`:

```sh
minisign -V -P "<public key line>" -m dist/manifest.json
```

### 5. Publish to the distribution point

The images are already in the registry (step 2). The release files go under the tag:

```sh
gh release create "v$VERSION" --verify-tag \
  dist/binaries/elohim-agent-linux-amd64 \
  dist/binaries/elohim-agent-linux-arm64 \
  dist/binaries/elohim-agent-windows-amd64.exe \
  dist/manifest.json \
  dist/manifest.json.minisig
```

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
- **GitHub's runners,** which `.github/workflows/check.yml` names by version (`ubuntu-26.04`, `windows-2025`).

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

`gh release create` in step 5 produces exactly this layout. Any HTTPS server and OCI registry that serve the same paths work, such as a lab's own.

## The signing key

- **Trusted keys** are compiled into the hub and the agent from [`internal/shared/release/trusted-keys.json`](../../internal/shared/release/trusted-keys.json). Each entry has the `algorithm` (`ed25519`) and `publicKey`, the base64 line of the minisign public key file. There's no runtime setting.
- **Creating the key** (once, pre-production): `minisign -G`, with a password. The secret key file and its password become secrets of the protected `release` environment in GitHub Actions; an encrypted offline backup is kept. The public key line goes into `trusted-keys.json`.
- **Rotating:** one release adds the new key beside the old one and is still signed with the old key. The next release is signed with the new key. Remove the old key once no hub or agent in use predates the first of those releases.
- **Test keys never go in that file.** `task check` fails if it lists a key from any `testdata` folder.
