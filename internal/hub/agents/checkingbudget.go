package agents

import (
	"errors"
	"log/slog"
	"sync"
	"time"
)

const (
	// checkingBudgetTime is how much time the hub spends, in any
	// checkingBudgetWindow, on checking what one machine's agent answers to
	// DescribeModules. An ordinary answer takes milliseconds and the worst
	// about 14 seconds, so without a limit a hostile agent could keep a
	// processor core busy.
	checkingBudgetTime   = 20 * time.Second
	checkingBudgetWindow = 5 * time.Minute
	// checkingSpellLength is how close together the checks are that count as
	// one spell, which bounds how many a checkingBudget remembers.
	checkingSpellLength = 30 * time.Second
)

// errCheckingBudgetSpent is why the hub stopped reading a DescribeModules
// answer: the machine has no checking time left.
var errCheckingBudgetSpent = errors.New("the machine's budget for checking its modules is spent")

// checkingBudget keeps the hub's checks of one machine's DescribeModules
// answers within checkingBudgetTime, whatever becomes of the answers. It's the
// machine's, not a connection's, so checks that run at the same time count
// together. The zero value is a whole budget.
type checkingBudget struct {
	mutex sync.Mutex // guards the fields below
	// spells are those that may still count, oldest first.
	spells []checkingSpell
	// isWaiting says the last admit found no time left.
	isWaiting bool
}

// checkingSpell is the time spent on the checks that ended within
// checkingSpellLength of startedAt.
type checkingSpell struct {
	startedAt time.Time
	timeSpent time.Duration
}

// spend takes the time that a check took off the budget, from endedAt until at
// least checkingBudgetWindow later.
func (budget *checkingBudget) spend(endedAt time.Time, checkDuration time.Duration) {
	budget.mutex.Lock()
	defer budget.mutex.Unlock()
	lastSpellIndex := len(budget.spells) - 1
	if lastSpellIndex >= 0 && endedAt.Sub(budget.spells[lastSpellIndex].startedAt) < checkingSpellLength {
		budget.spells[lastSpellIndex].timeSpent += checkDuration
		return
	}
	budget.spells = append(budget.spells, checkingSpell{startedAt: endedAt, timeSpent: checkDuration})
}

// hasTimeLeft says whether another check may start. That check may overrun the
// budget, by its own length.
func (budget *checkingBudget) hasTimeLeft(now time.Time) bool {
	budget.mutex.Lock()
	defer budget.mutex.Unlock()
	return budget.isTimeLeft(now)
}

// admit says whether the agent may be asked for its modules, for which there
// must be time left. It logs the first time there isn't since there last was.
func (budget *checkingBudget) admit(now time.Time, logger *slog.Logger) bool {
	budget.mutex.Lock()
	isAdmitted := budget.isTimeLeft(now)
	startsWaiting := !isAdmitted && !budget.isWaiting
	budget.isWaiting = !isAdmitted
	budget.mutex.Unlock()
	if startsWaiting {
		logger.Warn("checking the agent's modules took all the time that a machine gets; asking for them again once there is some",
			"budgetSeconds", checkingBudgetTime.Seconds(), "windowSeconds", checkingBudgetWindow.Seconds())
	}
	return isAdmitted
}

// isTimeLeft is hasTimeLeft for a caller that holds the mutex. It forgets the
// spells whose every check ended checkingBudgetWindow ago or longer.
func (budget *checkingBudget) isTimeLeft(now time.Time) bool {
	for len(budget.spells) > 0 && now.Sub(budget.spells[0].startedAt) >= checkingSpellLength+checkingBudgetWindow {
		budget.spells = budget.spells[1:]
	}
	var timeSpent time.Duration
	for _, spell := range budget.spells {
		timeSpent += spell.timeSpent
	}
	return timeSpent < checkingBudgetTime
}
