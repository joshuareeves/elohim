#!/bin/sh
# Publishes a finished release on GitHub: both images, then the release's page with
# its files, and last the tag latest of the hub's image (docs/process/release.md,
# step 5).
#
#   tools/publish-release.sh --version <version> --repository <owner>/<name> --folder <folder>
#
# Only the job "publish" of .github/workflows/release.yml runs it, one at a time. The
# job checks the version before. GH_TOKEN is GitHub's token, which may write the
# repository's releases and packages. <folder> is the one of tools/build-release.sh,
# with manifest.json.minisig in it.
#
# After any failure it can be run again, with the same files: it goes on from what is
# published already. It never replaces a published release, nor an image under a
# version's tag.
#
# This job can write, so the script runs only what GitHub's machine has: gh, skopeo
# and jq.
set -eu

version=
repository=
folder=
while [ $# -gt 0 ]; do
  [ $# -ge 2 ] || { echo "$1 has no value."; exit 1; }
  case "$1" in
    --version) version=$2 ;;
    --repository) repository=$2 ;;
    --folder) folder=$2 ;;
    *) echo "tools/publish-release.sh has no option $1."; exit 1 ;;
  esac
  shift 2
done
if [ -z "$version" ] || [ -z "$repository" ] || [ -z "$folder" ]; then
  echo "--version, --repository and --folder are required."
  exit 1
fi
cd "$folder"

tag=v$version
owner=${repository%%/*}
# The name of an image can't have capitals; the owner's can.
imagePrefix=ghcr.io/$(echo "$owner" | tr '[:upper:]' '[:lower:]')/elohim-
temporary=$(mktemp -d -t elohim-publish.XXXXXX)
trap 'rm -rf "$temporary"' EXIT
# Where skopeo keeps the account that it signs in with.
export REGISTRY_AUTH_FILE="$temporary/account.json"
# gh would report how it's used to another of GitHub's servers.
export GH_TELEMETRY=false

# manifestDigest <component>: the digest that the manifest has for its image.
manifestDigest() {
  jq --raw-output --arg component "$1" '.artifacts[] | select(.kind == "image" and .component == $component).digest' manifest.json
}

# The signature only covers the manifest. That these files are the ones it lists is
# checked here, before any is published. An archive has the digest of its image in it,
# and skopeo compares the image with that when it reads it.
jq --raw-output '.artifacts[] | select(.kind == "binary") | "\(.sha256)  ./\(.fileName)"' manifest.json | sort > "$temporary/wantedPrograms"
(cd binaries && find . -mindepth 1 -exec sha256sum {} +) > "$temporary/foundPrograms"
sort -o "$temporary/foundPrograms" "$temporary/foundPrograms"
cmp -s "$temporary/wantedPrograms" "$temporary/foundPrograms" || {
  echo "The programs aren't exactly those of the manifest, so nothing is published. The manifest lists:"
  cat "$temporary/wantedPrograms"
  echo "The folder has:"
  cat "$temporary/foundPrograms"
  exit 1
}
for component in agent hub; do
  foundDigest=$(tar -xO index.json < "$component-image.tar" | jq --raw-output '.manifests[].digest')
  [ "$foundDigest" = "$(manifestDigest "$component")" ] || {
    echo "The $component's image has the digest $foundDigest, and the manifest lists $(manifestDigest "$component"), so nothing is published."
    exit 1
  }
done
sha256sum binaries/* compose.yaml manifest.json manifest.json.minisig > "$temporary/files"
sed 's|^\([0-9a-f]*\)  \(binaries/\)\{0,1\}|sha256:\1  |' "$temporary/files" | sort > "$temporary/wantedFiles"

# With the drafts, which GitHub shows only to an account that may write.
gh api --paginate --slurp "repos/$repository/releases?per_page=100" > "$temporary/releases.json"
# Only a version without a hyphen can be the newest release, and only if it's higher
# than every other one. Others, such as a fix of an older version, move nothing.
isNewest=$(jq --arg tag "$tag" '
  def isRelease: test("^v[0-9]+\\.[0-9]+\\.[0-9]+$");
  def numbers: ltrimstr("v") | split(".") | map(tonumber);
  [.[][] | select(.draft | not).tag_name | select(isRelease and . != $tag) | numbers] as $others
  | ($tag | isRelease) and all($others[]; . < ($tag | numbers))' "$temporary/releases.json")

# copyImage <source> <image with its tag>: with all platforms and the same digest.
# GitHub's registry can refuse the first images of a new package while it still sets
# that up, so it's tried again. What is there already isn't uploaded twice.
copyImage() {
  attempt=1
  until skopeo copy --all --preserve-digests "$1" "docker://$2"; do
    [ "$attempt" -lt 3 ] || { echo "$2 can't be uploaded. Repeat the failed job, which goes on from here."; exit 1; }
    attempt=$((attempt + 1))
    sleep 20
  done
}

# isPackageMissing <package>: whether the owner has no such package yet. GitHub's
# registry doesn't say "not found" then, but denies access, which could have other
# reasons. So GitHub itself has to say it too, of a user and of an organization.
isPackageMissing() {
  grep --quiet --ignore-case --extended-regexp 'name unknown|denied|403 \(?forbidden' "$temporary/error" || return 1
  for ownerKind in users orgs; do
    # gh fails at a 404 too. The first line has the status.
    gh api --include "$ownerKind/$owner/packages/container/$1" > "$temporary/answer" || true
    head -n 1 "$temporary/answer" | grep --quiet '^HTTP/[0-9.]* 404' || return 1
  done
}

# checkImageTag <component>: stops unless the version's tag is free, or already on the
# image that is to be published. A clear answer is needed: after a lost connection,
# say, an image that others use already could be replaced.
checkImageTag() {
  image=$imagePrefix$1
  result=0
  skopeo inspect --raw "docker://$image:$tag" > "$temporary/published" 2> "$temporary/error" || result=$?
  if [ "$result" -eq 0 ]; then
    publishedDigest=sha256:$(sha256sum < "$temporary/published" | cut -d ' ' -f 1)
    [ "$publishedDigest" = "$(manifestDigest "$1")" ] || {
      echo "$image:$tag is published already, as another image: $publishedDigest. It isn't replaced. Release the next version instead."
      exit 1
    }
  # With 2, skopeo says that the registry has no such image.
  elif [ "$result" -ne 2 ] && ! isPackageMissing "elohim-$1"; then
    cat "$temporary/error"
    echo "The registry doesn't say clearly whether $image:$tag is published already, so nothing is uploaded. Repeat the failed job."
    exit 1
  fi
}

printf '%s' "$GH_TOKEN" | skopeo login --username "$owner" --password-stdin ghcr.io

if jq --exit-status --arg tag "$tag" 'any(.[][]; .tag_name == $tag and (.draft | not))' "$temporary/releases.json" > /dev/null; then
  jq --raw-output --arg tag "$tag" '.[][] | select(.tag_name == $tag and (.draft | not)).assets[] | "\(.digest)  \(.name)"' "$temporary/releases.json" | sort > "$temporary/publishedFiles"
  cmp -s "$temporary/wantedFiles" "$temporary/publishedFiles" || {
    echo "$tag is published already, with other files. It isn't changed. Release the next version instead. It has:"
    cat "$temporary/publishedFiles"
    echo "This run has:"
    cat "$temporary/wantedFiles"
    exit 1
  }
  echo "$tag is published already, with the same files."
else
  # Both before the first upload.
  checkImageTag agent
  checkImageTag hub
  copyImage oci-archive:agent-image.tar "${imagePrefix}agent:$tag"
  copyImage oci-archive:hub-image.tar "${imagePrefix}hub:$tag"

  # As users fetch them. The image's digest covers those of all its platforms, which
  # skopeo compares.
  unavailableImages=
  for component in agent hub; do
    fetchedFolder=$temporary/$component
    if ! skopeo copy --all --preserve-digests --src-no-creds "docker://$imagePrefix$component:$tag" "dir:$fetchedFolder"; then
      unavailableImages="$unavailableImages $imagePrefix$component"
    elif [ "sha256:$(sha256sum < "$fetchedFolder/manifest.json" | cut -d ' ' -f 1)" != "$(manifestDigest "$component")" ]; then
      echo "The registry has another image as $imagePrefix$component:$tag than the one that the manifest lists."
      exit 1
    fi
  done
  [ -z "$unavailableImages" ] || {
    echo "The release isn't published yet: without an account, nobody can fetch$unavailableImages."
    echo "If skopeo says above that access is denied, the package isn't public yet:"
    echo "  1. Open https://github.com/$owner?tab=packages, and there each package that is named above."
    echo "  2. Under \"Package settings\", at the bottom, choose \"Change visibility\" and \"Public\"."
    echo "  3. On the page of this run, choose \"Re-run failed jobs\". It goes on from here, without another approval."
    exit 1
  }

  # A draft is left over when this job was stopped. Its files may be incomplete.
  for draftId in $(jq --arg tag "$tag" '.[][] | select(.tag_name == $tag and .draft).id' "$temporary/releases.json"); do
    gh api --method DELETE "repos/$repository/releases/$draftId"
  done

  # Never with --target: GitHub refuses this job's token a release for a commit whose
  # workflows aren't those of the newest main. Without it, GitHub looks at main itself.
  case "$version" in
    *-*) isPrerelease=true ;;
    *) isPrerelease=false ;;
  esac
  gh release create "$tag" --repo "$repository" --verify-tag --draft --prerelease="$isPrerelease" --notes-file page.md \
    binaries/* compose.yaml manifest.json manifest.json.minisig
  # From here on, nothing of the release can be changed.
  gh release edit "$tag" --repo "$repository" --draft=false --latest="$isNewest"
fi

if [ "$isNewest" = true ]; then
  copyImage "docker://${imagePrefix}hub@$(manifestDigest hub)" "${imagePrefix}hub:latest"
fi
