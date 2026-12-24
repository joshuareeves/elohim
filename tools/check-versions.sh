#!/bin/sh
# Stops with a message for every tool of task check that isn't installed in
# the version of versions.env. It's the first step of task check, so that the
# same commit gets the same answer on every machine.
#
# What comes with the system, such as Docker and git, isn't compared: GitHub
# updates that on its machines without a commit of ours.
set -eu

# shellcheck source=tools/versions.env
. "$(dirname "$0")/versions.env"

# As in task powershell-scripts.
export DOTNET_SYSTEM_GLOBALIZATION_INVARIANT=1 POWERSHELL_TELEMETRY_OPTOUT=1

# goProgramVersion <program>: the version of the module that a program was
# built from. Go writes it into the program, however that prints its own.
goProgramVersion() {
  # A missing program has no version, which compare reports as "none".
  program=$(command -v "$1") || return 0
  go version -m "$program" | awk '$1 == "mod" { sub(/^v/, "", $3); print $3 }'
}

# moduleVersions <module>: PowerShell keeps several versions side by side.
moduleVersions() {
  pwsh -NoProfile -Command "(Get-Module -ListAvailable -Name $1).Version -join ' '"
}

differs=false
# compare <tool> <required version> <installed versions>: one of those that
# are installed is enough, as the checks ask for the required one by number.
compare() {
  case " $3 " in
    *" $2 "*) ;;
    *)
      echo "$1 $2 is required, but the installed version is: ${3:-none}"
      differs=true
      ;;
  esac
}

# "|| true", as a missing Go or Node has no version either: the script goes on
# to compare, which reports it as "none", and to the other tools.
goInstalled=$(go env GOVERSION) || true
compare Go "$goVersion" "${goInstalled#go}"
nodeInstalled=$(node --version) || true
compare Node "$nodeVersion" "${nodeInstalled#v}"
compare Task "$taskVersion" "$(goProgramVersion task)"
compare golangci-lint "$golangciLintVersion" "$(goProgramVersion golangci-lint)"
compare govulncheck "$govulncheckVersion" "$(goProgramVersion govulncheck)"
compare osv-scanner "$osvScannerVersion" "$(goProgramVersion osv-scanner)"
compare gitleaks "$gitleaksVersion" "$(goProgramVersion gitleaks)"
compare buf "$bufVersion" "$(goProgramVersion buf)"
compare shellcheck "$shellcheckVersion" "$(shellcheck --version | sed -n 's/^version: //p')"
# shellcheck disable=SC2016 # a variable of PowerShell, not of this script
compare PowerShell "$powershellVersion" "$(pwsh -NoProfile -Command '$PSVersionTable.PSVersion.ToString()')"
compare PSScriptAnalyzer "$scriptAnalyzerVersion" "$(moduleVersions PSScriptAnalyzer)"
compare Pester "$pesterVersion" "$(moduleVersions Pester)"
compare Semgrep "$semgrepVersion" "$(semgrep --version)"

if [ "$differs" = true ]; then
  echo "The versions are in tools/versions.env. tools/install.sh installs them all into a folder of their own."
  exit 1
fi
