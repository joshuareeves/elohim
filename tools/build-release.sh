#!/bin/sh
# Builds a release: the agent's and the hub's programs, both images, the
# manifest, compose.yaml and the text of the release's page. It publishes
# nothing and signs nothing (docs/process/release.md).
#
#   tools/build-release.sh --version <version> --repository <owner>/<name> --output <folder>
#
# The version is the tag without its v. The repository is the one on GitHub whose
# releases the files will be among, and its owner's images are in GitHub's
# registry. Everything goes into <folder>, which must not exist yet. Paths are
# seen from the root of the source code.
#
# Tests publish elsewhere, and have a change list of their own:
#   --server <https address>, --registry <host>, --change-list <file>
#
# The machine must have Go, Node and Task (tools/install.sh), jq, and a Docker
# that can write an image for several platforms into a file.
set -eu
cd "$(dirname "$0")/.."

server=https://github.com
registry=ghcr.io
changeList=CHANGELOG.md
version=
repository=
folder=
while [ $# -gt 0 ]; do
  [ $# -ge 2 ] || { echo "$1 has no value."; exit 1; }
  case "$1" in
    --version) version=$2 ;;
    --repository) repository=$2 ;;
    --output) folder=$2 ;;
    --server) server=$2 ;;
    --registry) registry=$2 ;;
    --change-list) changeList=$2 ;;
    *) echo "tools/build-release.sh has no option $1."; exit 1 ;;
  esac
  shift 2
done
[ -n "$folder" ] || { echo "--output is required."; exit 1; }

# Go splits the value of -ldflags at spaces, so whatever goes into it is checked
# first. Only the version and these addresses do.
addresses=$(go run ./cmd/elohim-release addresses --version "$version" --server "$server" --repository "$repository" --registry "$registry")
{ read -r releaseFilesUrl && read -r agentImage && read -r hubImage; } <<Addresses
$addresses
Addresses

# exportImage <options and folder>: builds an image for both platforms and writes
# it to standard output, as an archive in OCI's format.
exportImage() {
  docker buildx build --platform linux/amd64,linux/arm64 --output type=oci "$@"
}
# Both are tried before the build, since the programs take minutes to build: jq
# first, and Docker with an empty image.
jq --version > /dev/null || {
  echo "jq isn't installed or doesn't run. The build reads the images' digests with it."
  exit 1
}
echo "FROM scratch" | exportImage - > /dev/null || {
  echo "Docker couldn't write an image for several platforms into a file; its own message is above. Most likely it doesn't keep its images in the containerd image store: https://docs.docker.com/engine/storage/containerd/"
  exit 1
}

mkdir -p "$(dirname "$folder")"
# The agent's programs are alone in their folder: the manifest's command refuses
# any other file there.
mkdir "$folder" "$folder/binaries" "$folder/hub"

# buildProgram <os> <architecture> <linker flags> <package> <file>
buildProgram() {
  CGO_ENABLED=0 GOOS=$1 GOARCH=$2 go build -trimpath -ldflags "$3" -o "$5" "$4"
}
versionFlag="-X elohim/internal/shared/version.number=v$version"
buildProgram linux amd64 "$versionFlag" ./cmd/elohim-agent "$folder/binaries/elohim-agent-linux-amd64"
buildProgram linux arm64 "$versionFlag" ./cmd/elohim-agent "$folder/binaries/elohim-agent-linux-arm64"
buildProgram windows amd64 "$versionFlag" ./cmd/elohim-agent "$folder/binaries/elohim-agent-windows-amd64.exe"

# The hub's programs have the UI in them, and the addresses as the defaults of
# its settings.
task web-build
hubFlags="$versionFlag -X elohim/internal/hub/settings.builtInReleaseFilesURL=$releaseFilesUrl -X elohim/internal/hub/settings.builtInAgentImageRepository=$agentImage"
for architecture in amd64 arm64; do
  buildProgram linux "$architecture" "$hubFlags" ./cmd/elohim-hub "$folder/hub/elohim-hub-linux-$architecture"
done

exportImage --file deploy/agent.Dockerfile "$folder/binaries" > "$folder/agent-image.tar"
exportImage --file deploy/hub.Dockerfile "$folder/hub" > "$folder/hub-image.tar"
# imageDigest <archive>: the digest under which the registry will have the image,
# with all its platforms. A manifest with another text for it isn't written.
imageDigest() {
  tar -xO index.json < "$1" | jq --raw-output '.manifests[].digest'
}

go run ./cmd/elohim-release manifest --version "$version" --binaries "$folder/binaries" \
  --agent-image-digest "$(imageDigest "$folder/agent-image.tar")" --hub-image-digest "$(imageDigest "$folder/hub-image.tar")" \
  --output "$folder/manifest.json"
go run ./cmd/elohim-release compose --template deploy/compose.yaml --hub-image "$hubImage" \
  --manifest "$folder/manifest.json" --output "$folder/compose.yaml"
go run ./cmd/elohim-release page --version "$version" --server "$server" --repository "$repository" --registry "$registry" \
  --change-list "$changeList" --compose "$folder/compose.yaml" --output "$folder/page.md"
