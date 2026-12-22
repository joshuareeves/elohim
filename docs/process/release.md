# Cutting a release

How a release is built, signed and published. The design and its reasons are in [ARCHITECTURE §14 and §15](../ARCHITECTURE.md#14-technology-stack) and the spec [m1/release-manifest](../specs/m1/release-manifest.md).

> **Status:** the CI release workflow and the real signing key don't exist yet (pre-production infrastructure). Until the key is added to `trusted-keys.json`, builds trust no key and no release verifies. The steps below are what the workflow will run, and they work by hand against a test registry.

> **For the workflow:** it runs `task check` first, which compares `api/proto` with the local branch `main` and fails without one. A checkout of a tag doesn't have it, so the workflow has to fetch it: `git fetch origin main:main`.

## What a release is

One tag `vX.Y.Z` on `main` gives one release, with every part at that version:

| Artifact | Where it goes |
|---|---|
| Agent binaries for `linux/amd64`, `linux/arm64` and `windows/amd64` | release files |
| `manifest.json` and `manifest.json.minisig` | release files |
| Multi-arch agent image | image registry |
| Multi-arch hub image | image registry |

The **manifest** lists each agent binary's SHA-256 and each image's index digest. It is signed with [minisign](https://jedisct1.github.io/minisign/). A hub fetches the manifest for its own version, verifies it with the keys compiled into it, and from then on pins every install and update to those hashes. Agents verify the manifest again before installing an update.

The `elohim` CLI isn't in the manifest yet, so it's released unsigned.

## Steps

`VERSION` is the tag without its `v` (`0.3.0` for the tag `v0.3.0`). The manifest holds that bare version; paths and image tags add the `v` back.

```sh
VERSION=0.3.0
```

### 1. Build the agent binaries

Into a folder that holds nothing else:

```sh
mkdir -p dist/binaries
LDFLAGS="-X elohim/internal/shared/version.number=v$VERSION"
CGO_ENABLED=0 GOOS=linux   GOARCH=amd64 go build -trimpath -ldflags "$LDFLAGS" -o dist/binaries/elohim-agent-linux-amd64       ./cmd/elohim-agent
CGO_ENABLED=0 GOOS=linux   GOARCH=arm64 go build -trimpath -ldflags "$LDFLAGS" -o dist/binaries/elohim-agent-linux-arm64       ./cmd/elohim-agent
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "$LDFLAGS" -o dist/binaries/elohim-agent-windows-amd64.exe ./cmd/elohim-agent
```

The file names are fixed: `elohim-agent-<os>-<architecture>`, plus `.exe` on Windows.

### 2. Build and push the images

Each image is pushed for `linux/amd64` and `linux/arm64` under one tag. `--metadata-file` records the digest of the image index, which is what the manifest pins.

```sh
AGENT_IMAGE=ghcr.io/<owner>/elohim-agent
HUB_IMAGE=ghcr.io/<owner>/elohim-hub

docker buildx build --platform linux/amd64,linux/arm64 \
  --file deploy/agent.Dockerfile --tag "$AGENT_IMAGE:v$VERSION" --push --metadata-file dist/agent-image.json dist/binaries
docker buildx build --platform linux/amd64,linux/arm64 --build-arg VERSION="v$VERSION" \
  --file deploy/hub.Dockerfile --tag "$HUB_IMAGE:v$VERSION" --push --metadata-file dist/hub-image.json .

AGENT_IMAGE_DIGEST=$(jq -r '."containerimage.digest"' dist/agent-image.json)
HUB_IMAGE_DIGEST=$(jq -r '."containerimage.digest"' dist/hub-image.json)
```

The `v<version>` tag is for people. The hub never uses a tag: it pulls `<agent image repository>@<digest>` with the digest from the manifest.

The agent's image is made from the binaries of step 1, copied as they are: it holds the same files whose hashes the manifest lists.

> `deploy/hub.Dockerfile` isn't in the repo yet; it arrives with the hub's container packaging. Its command above is a placeholder until then.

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

`gh release create` in step 5 produces exactly this layout. Any HTTPS server and OCI registry that serve the same paths work, such as a lab's own.

## The signing key

- **Trusted keys** are compiled into the hub and the agent from [`internal/shared/release/trusted-keys.json`](../../internal/shared/release/trusted-keys.json). Each entry has the `algorithm` (`ed25519`) and `publicKey`, the base64 line of the minisign public key file. There's no runtime setting.
- **Creating the key** (once, pre-production): `minisign -G`, with a password. The secret key file and its password become secrets of the protected `release` environment in GitHub Actions; an encrypted offline backup is kept. The public key line goes into `trusted-keys.json`.
- **Rotating:** one release adds the new key beside the old one and is still signed with the old key. The next release is signed with the new key. Remove the old key once no hub or agent in use predates the first of those releases.
- **Test keys never go in that file.** `task check` fails if it lists a key from any `testdata` folder.
