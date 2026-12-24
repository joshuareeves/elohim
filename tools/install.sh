#!/bin/sh
# Installs the tools of task check, in the versions of versions.env, on a
# fresh Linux machine for amd64 (GitHub's; a container works too):
#
#   tools/install.sh <folder>
#
# They go into <folder>, which must not exist yet. Put <folder>/bin first on
# the PATH: the machine may have other versions of the same tools. PowerShell
# looks for its modules in the home directory, so those two go there.
#
# The machine must have curl, git, a C compiler and Python with its venv
# module. Everything else that task check needs from the system is in
# .github/workflows/check.yml or comes with GitHub's machine.
#
# Nothing downloaded is used before it's checked: against the SHA-256 in
# versions.env or semgrep.hashes, or by go install against Go's checksum
# database.
set -eu

folder=${1:?"usage: tools/install.sh <folder>"}
toolsFolder=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=tools/versions.env
. "$toolsFolder/versions.env"

mkdir -p "$(dirname "$folder")"
mkdir "$folder" "$folder/bin"
folder=$(cd "$folder" && pwd)
PATH="$folder/bin:$PATH"
temporary=$(mktemp -d -t elohim-tools.XXXXXX)
trap 'rm -rf "$temporary"' EXIT

# download <tool> <SHA-256> <URL>: fetches a file to $temporary/<tool>, and
# stops the script if it isn't the one that versions.env describes.
download() {
  curl --fail --silent --show-error --location --retry 5 --retry-all-errors --output "$temporary/$1" "$3"
  echo "$2  $temporary/$1" | sha256sum --check --status || {
    echo "The download of $1 isn't the file whose SHA-256 is in tools/versions.env, so nothing is installed: $3"
    exit 1
  }
}

# All of them first, so that nothing is unpacked if one is wrong.
download go "$goSha256" "https://go.dev/dl/go$goVersion.linux-amd64.tar.gz"
download node "$nodeSha256" "https://nodejs.org/dist/v$nodeVersion/node-v$nodeVersion-linux-x64.tar.xz"
download shellcheck "$shellcheckSha256" "https://github.com/koalaman/shellcheck/releases/download/v$shellcheckVersion/shellcheck-v$shellcheckVersion.linux.x86_64.tar.xz"
download powershell "$powershellSha256" "https://github.com/PowerShell/PowerShell/releases/download/v$powershellVersion/powershell-$powershellVersion-linux-x64.tar.gz"
download PSScriptAnalyzer "$scriptAnalyzerSha256" "https://www.powershellgallery.com/api/v2/package/PSScriptAnalyzer/$scriptAnalyzerVersion"
download Pester "$pesterSha256" "https://www.powershellgallery.com/api/v2/package/Pester/$pesterVersion"

# Go's archive holds a folder go already.
tar -xf "$temporary/go" -C "$folder"
mkdir "$folder/node" "$folder/shellcheck" "$folder/powershell"
tar -xf "$temporary/node" -C "$folder/node" --strip-components 1
tar -xf "$temporary/shellcheck" -C "$folder/shellcheck" --strip-components 1
tar -xf "$temporary/powershell" -C "$folder/powershell"
chmod +x "$folder/powershell/pwsh"
for program in go/bin/go go/bin/gofmt node/bin/node node/bin/npm node/bin/npx shellcheck/shellcheck powershell/pwsh; do
  ln -s "$folder/$program" "$folder/bin/"
done

# installModule <module> <version>: a package of the gallery is a zip file.
installModule() {
  moduleFolder="$HOME/.local/share/powershell/Modules/$1/$2"
  rm -rf "$moduleFolder"
  mkdir -p "$moduleFolder"
  python3 -m zipfile --extract "$temporary/$1" "$moduleFolder"
}
installModule PSScriptAnalyzer "$scriptAnalyzerVersion"
installModule Pester "$pesterVersion"

# goInstall <package>: builds a program with the Go from above. One that needs
# a newer Go fails here instead of fetching it. The source code and what Go
# keeps of the builds is 6 GB, nearly half of the disk of GitHub's machine, so
# it goes at the end.
#
# Go gets no other settings, neither from the environment (env -i) nor from
# its settings file (GOENV=off): GOSUMDB, GONOSUMDB and GOPRIVATE, for example,
# would have it use source code that its checksum database didn't check.
goInstall() {
  env -i PATH="$PATH" HOME="$HOME" TMPDIR="$temporary" GOENV=off GOTOOLCHAIN=local GOBIN="$folder/bin" \
    GOMODCACHE="$temporary/modules" GOCACHE="$temporary/builds" GOFLAGS=-modcacherw go install "$1"
}
goInstall "github.com/go-task/task/v3/cmd/task@v$taskVersion"
goInstall "github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v$golangciLintVersion"
goInstall "golang.org/x/vuln/cmd/govulncheck@v$govulncheckVersion"
goInstall "github.com/google/osv-scanner/v2/cmd/osv-scanner@v$osvScannerVersion"
goInstall "github.com/zricethezav/gitleaks/v8@v$gitleaksVersion"
goInstall "github.com/bufbuild/buf/cmd/buf@v$bufVersion"

python3 -m venv "$folder/semgrep"
# Only finished packages: building one would run its code, and fetch the tools
# for that without a hash.
"$folder/semgrep/bin/pip" install --quiet --no-cache-dir --require-hashes --only-binary :all: --requirement "$toolsFolder/semgrep.hashes"
ln -s "$folder/semgrep/bin/semgrep" "$folder/bin/"
