#!/usr/bin/env bash
# Runs Go tests several times on simulated slow machines, to find those that
# depend on timing before a release does (docs/process/release.md):
#
#   tools/slow-tests.sh <arguments of go test>
#
# Each machine is 4 of this PC's processors with as many busy programs on them, and
# has its temporary files on the disk. As many as this PC has processors for run side
# by side, with 4 processors left over, and each runs the tests once: a round. It ends
# with 0 only if every round passed. The logs of failed rounds stay in .task/slow-tests.
#
# When it ends or is interrupted, it stops all that it started, except a program in a
# session of its own (see stopTests). SIGKILL leaves it no time for that: the rounds
# then run to their end, stop their busy programs by themselves, and only the folder in
# /var/tmp stays. SIGKILL to the shell of a round leaves that round's tests and busy
# programs running.
set -euo pipefail
# Every job gets a process group with its own process ID as the number, so that all it
# started can be stopped with it. Ctrl-C then reaches only this script.
set -m
cd "$(dirname "$0")/.."

machineProcessors=4
machineCount=$((($(nproc) - 4) / machineProcessors))
if [ "$machineCount" -lt 1 ]; then machineCount=1; fi
logFolder=.task/slow-tests/$(date +%F-%H%M%S)

# waitForJobs returns once all jobs of this shell have ended, or a signal has come. The
# traps only note the signal in interruptedCode: Bash can take a second one in the middle
# of a trap that does more, and then break off. A signal can also come right before
# Bash's own wait, which then goes on until the job ends. So this looks every second.
waitForJobs() {
  while [ "$interruptedCode" -eq 0 ] && [ -n "$(jobs -pr)" ]; do
    # Nobody writes into this pipe. A sleep would be one more process to stop. It's
    # opened for writing too, since opening it would wait for a writer otherwise.
    read -r -t 1 <> "$scratch/pause" || true
  done
}

# runTests <arguments of go test>
runTests() {
  for ((busyProgram = 1; busyProgram <= machineProcessors; busyProgram++)); do
    while true; do :; done &
  done
  # Without -count=1 Go would answer from its cache. The time limit is for each package,
  # and Go's own of 10 minutes could be too short here.
  go test -count=1 -timeout 40m "$@"
}

# runMachine <round> <arguments of go test>: ends as the tests do, or soon after
# SIGTERM. Before it ends, it stops the tests' process group.
runMachine() {
  # Not $!, which is the round before this one until the tests have started.
  testsGroupId=""
  trap stopTests EXIT
  trap 'interruptedCode=143' TERM
  set -m # it isn't handed on to a job
  export TMPDIR=$scratch/$1
  mkdir "$TMPDIR"
  firstProcessor=$((($1 - 1) * machineProcessors))
  shift
  # For all that this shell starts. Go reads from it how many processors there are, and
  # so how much runs at once.
  taskset --pid --cpu-list "$firstProcessor-$((firstProcessor + machineProcessors - 1))" "$BASHPID" > /dev/null
  runTests "$@" < /dev/null &
  testsGroupId=$!
  waitForJobs
  [ "$interruptedCode" -eq 0 ] || exit "$interruptedCode"
  wait "$testsGroupId"
}

# stopTests stops the tests' process group. Its busy programs run until then, so the
# number can't belong to another group yet. A program that a test started in a session
# of its own isn't in the group. The only one is the hub on a terminal
# (cmd/elohim-hub/terminal_linux_test.go): with its test the terminal goes too, and
# Linux then ends the hub with SIGHUP.
stopTests() {
  if [ -z "$testsGroupId" ]; then return; fi
  kill -KILL -- "-$testsGroupId"
  while kill -0 -- "-$testsGroupId" 2> /dev/null; do sleep 0.1; done
}

cleanUp() {
  # Only those that still run: the number of one that has ended can be another
  # program's by now. A list of our own could lack one that has only just started.
  for roundProcessId in $(jobs -pr); do
    kill "$roundProcessId" 2> /dev/null || true # it can have ended just now
  done
  wait
  # A test that was stopped can leave folders that nobody may write to.
  chmod -R u+rwX "$scratch"
  rm -rf "$scratch"
}

# Not /tmp, which is often in memory. This one outlives a restart, so it's on the disk.
# The name is short because the path of a test's socket has a limit.
scratch=$(mktemp -d /var/tmp/slow.XXXXXX)
trap cleanUp EXIT
mkfifo "$scratch/pause"
interruptedCode=0
trap 'interruptedCode=129' HUP
trap 'interruptedCode=130' INT
trap 'interruptedCode=143' TERM

echo "$machineCount rounds side by side, each on $machineProcessors processors."
roundProcessIds=()
for ((round = 1; round <= machineCount; round++)); do
  runMachine "$round" "$@" > "$scratch/round-$round.log" 2>&1 &
  roundProcessIds+=("$!")
done
waitForJobs
trap '' HUP INT TERM # what is left takes only a moment
[ "$interruptedCode" -eq 0 ] || exit "$interruptedCode"

failedCount=0
for ((round = 1; round <= machineCount; round++)); do
  if wait "${roundProcessIds[round - 1]}"; then
    echo "Round $round passed."
    continue
  fi
  failedCount=$((failedCount + 1))
  mkdir -p "$logFolder"
  mv "$scratch/round-$round.log" "$logFolder"
  echo "Round $round failed. Its log is $logFolder/round-$round.log, and these are its failures:"
  # The last pattern is a test that ran when the time limit was reached.
  grep --extended-regexp -e '--- FAIL: |^FAIL[[:space:]]|panic: |^[[:space:]]+Test[^ ]+ \([^ ]+\)$' "$logFolder/round-$round.log" |
    sed "s/^/round $round: /" || echo "round $round: none that Go names"
done
echo "$failedCount of $machineCount rounds failed, after $((SECONDS / 60)) minutes."
[ "$failedCount" -eq 0 ]
