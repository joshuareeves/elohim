#!/usr/bin/env bash
# Runs the Go tests of every package outside the hub on GitHub's Windows
# machine, with Git Bash (docs/specs/m2/ci.md, ACs 8 and 9):
#
#   tools/test-windows.sh
#
# A failure doesn't keep the rest from running. At the end it lists the tests
# that were skipped, with their reasons, and what failed.
set -euo pipefail
cd "$(dirname "$0")/.."
# shellcheck source=tools/versions.env
. tools/versions.env

# Go gets no other settings, neither from the environment nor from its settings
# file: some would have it use source code, or a Go, that its checksum database
# didn't check. The machine's own Go fetches the one of versions.env.
unset "${!GO@}"
export GOENV=off GOTOOLCHAIN="go$goVersion" CGO_ENABLED=0
goInstalled=$(go env GOVERSION)
if [ "$goInstalled" != "go$goVersion" ]; then
  echo "Go $goVersion is required (tools/versions.env), but $goInstalled answers."
  exit 1
fi

# -e, since web can't be loaded without the UI's build, which isn't made here. A
# package that is really broken is listed too, and fails its test.
packageList=$(go list -e -tags faultinjection ./... | awk '!/^elohim\/(internal\/hub|cmd\/elohim-hub|web)(\/|$)/')
if [ -z "$packageList" ]; then
  echo "There are no packages to test."
  exit 1
fi
mapfile -t packages <<< "$packageList"

log=$(mktemp)
trap 'rm -f "$log"' EXIT
hasFailed=false
# runTests <arguments of go test>: a test that hangs ends with its package after
# the time limit, and Go prints where it was. The slowest package takes 36
# seconds there. Both runs can hang within the job's limit of 10 minutes.
runTests() {
  go test -v -count=1 -tags faultinjection -timeout 3m "$@" 2>&1 | tee -a "$log" || hasFailed=true
}

# The processor's test needs a machine that has nothing else to do.
usageTest='^TestRealProcessorUsageRisesUnderLoad$'
runTests -skip "$usageTest" "${packages[@]}"
runTests -run "$usageTest" ./internal/agent/collector
# Go calls it a success when no test has that name.
if ! grep --quiet --extended-regexp -e '--- (PASS|FAIL): TestRealProcessorUsageRisesUnderLoad ' "$log"; then
  echo "The test of the processor's usage didn't run." | tee -a "$log"
  hasFailed=true
fi

echo
echo "Skipped tests, with the reason before each:"
# Go says whose output follows, since tests can take turns, and ends a subtest only
# after its parent. Its own words can stand behind output that has no line end.
awk '
  /=== (RUN|PAUSE|CONT|NAME) +[^ ]+$/ {
    name = $NF
    if (/=== RUN /) output[name] = "" # another package can have a test of that name
    next
  }
  /--- (PASS|FAIL|SKIP): [^ ]+ \([^ ]+\)$/ {
    name = $(NF - 1)
    if (/--- SKIP: /) print output[name] $0
    next
  }
  { output[name] = output[name] $0 "\n" }
' "$log"
echo
echo "Failures (the details are above):"
grep --extended-regexp -e '--- FAIL: |^FAIL.|panic: |^The test of ' "$log" || echo "none"
[ "$hasFailed" = false ]
