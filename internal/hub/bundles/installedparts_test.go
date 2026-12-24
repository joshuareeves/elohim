package bundles

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// What the test of the real installation (installation_windows_test.go) decides
// from what it reads. It's apart from that test so that task check, on Linux,
// tests it too. AC numbers refer to spec m2/ci.

// installedParts is everything of Elohim's agent that is on a Windows machine,
// as installedparts.ps1 prints it. Its names there are written as ProcessId and
// Sha256, which encoding/json matches too, since it ignores case.
type installedParts struct {
	Services  []windowsService
	Processes []agentProcess
	// Listeners and FirewallRules also hold what isn't Elohim's, if it's for
	// one of the test's two ports.
	Listeners     []portListener
	FirewallRules []firewallRule
	EventSources  []string
	// Files are the agent's folder and everything in it.
	Files []installedFile
}

type windowsService struct {
	Name, State, StartMode, Account, Command string
	// ProcessID is 0 for a service that isn't running.
	ProcessID int
}

type agentProcess struct {
	ID      int
	Program string
}

type portListener struct {
	Address         string
	Port, ProcessID int
}

// firewallRule has Windows' words for its values, such as "True" and "Inbound".
type firewallRule struct {
	Name, Enabled, Direction, Action, Profile, Protocol string
	LocalPorts, RemoteAddresses                         []string
}

type installedFile struct {
	Path string
	// SHA256 is "" for a folder.
	SHA256    string
	ChangedAt string
	Access    fileAccess
}

// fileAccess is who may do what with a file or folder. Accounts are security
// identifiers, whose names differ with Windows' language.
type fileAccess struct {
	Owner string
	// IsProtected is whether it takes nothing over from the folder it's in.
	IsProtected bool
	Entries     []accessEntry
}

// accessEntry has numbers of Windows' own: Rights is an access mask, and
// Inheritance and Propagation are .NET's flags of these names.
type accessEntry struct {
	Holder                           string
	IsAllowed                        bool
	Rights, Inheritance, Propagation int64
}

const (
	systemIdentifier         = "S-1-5-18"
	administratorsIdentifier = "S-1-5-32-544"
	usersIdentifier          = "S-1-5-32-545"
	// trustedInstallerIdentifier is Windows' own installer, which holds rights
	// on everything in Program Files.
	trustedInstallerIdentifier = "S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464"
	// creatorOwnerIdentifier stands for whoever creates something in a folder.
	creatorOwnerIdentifier = "S-1-3-0"

	// readAndRunRights are FILE_GENERIC_READ and FILE_GENERIC_EXECUTE. Every
	// other right lets its holder change something.
	readAndRunRights = 0x1200a9
	// passedOnReadAndRunRights are GENERIC_READ and GENERIC_EXECUTE, which an
	// entry can have instead if it's only for what is created in a folder.
	passedOnReadAndRunRights = 0xa0000000
	// fullRights is FILE_ALL_ACCESS.
	fullRights = 0x1f01ff

	// inheritedByAll is .NET's ContainerInherit and ObjectInherit.
	inheritedByAll = 3
	// inheritOnly is .NET's flag for an entry that isn't for the folder itself,
	// only for what is created in it.
	inheritOnly = 2
)

// split returns the names of the kinds of parts that are on the machine, and of
// those that aren't.
func (parts installedParts) split() (present, missing []string) {
	for _, kind := range []struct {
		name  string
		count int
	}{
		{"service", len(parts.Services)},
		{"process", len(parts.Processes)},
		{"listener", len(parts.Listeners)},
		{"firewall rule", len(parts.FirewallRules)},
		{"event source", len(parts.EventSources)},
		{"folder", len(parts.Files)},
	} {
		if kind.count > 0 {
			present = append(present, kind.name)
		} else {
			missing = append(missing, kind.name)
		}
	}
	return present, missing
}

// refuseMachine returns why the test must not install and remove an agent on
// this machine, nil if it may: only on one of GitHub's own, which is thrown away
// afterwards, and only if there is nothing of Elohim yet. The second protects a
// real agent also where somebody has set both variables. readParts isn't called
// on any other machine.
func refuseMachine(readVariable func(name string) string, readParts func() (installedParts, error)) error {
	// GITHUB_ACTIONS is also set on a runner of one's own, which can be a PC.
	for _, variable := range []struct{ name, want string }{{"GITHUB_ACTIONS", "true"}, {"RUNNER_ENVIRONMENT", "github-hosted"}} {
		if value := readVariable(variable.name); value != variable.want {
			return fmt.Errorf("this isn't one of GitHub's own machines: %s is %q, not %q", variable.name, value, variable.want)
		}
	}
	parts, readError := readParts()
	if readError != nil {
		return fmt.Errorf("can't tell whether an agent is installed here: %w", readError)
	}
	if present, _ := parts.split(); len(present) > 0 {
		return fmt.Errorf("something of Elohim, or on the test's ports, is here already: %s", strings.Join(present, ", "))
	}
	return nil
}

// isAdministration reports whether holder is the system or the administrators.
func isAdministration(holder string) bool {
	return holder == systemIdentifier || holder == administratorsIdentifier
}

// stateFolderProblems returns what is wrong with the permissions of the state
// folder: it must take over none, and give full access, also to what is in it, to
// the system and the administrators, and nothing to anybody else.
func stateFolderProblems(access fileAccess) []string {
	problems := stateFileProblems(access)
	if !access.IsProtected {
		problems = append(problems, "it takes over permissions from the folder it's in")
	}
	holders := map[string]struct{}{}
	for _, entry := range access.Entries {
		holders[entry.Holder] = struct{}{}
		if want := (accessEntry{entry.Holder, true, fullRights, inheritedByAll, 0}); entry != want {
			problems = append(problems, fmt.Sprintf("the entry %+v isn't %+v", entry, want))
		}
	}
	if len(access.Entries) != 2 || len(holders) != 2 {
		problems = append(problems, fmt.Sprintf("it has %d entries for %d accounts, not one each for the system and the administrators", len(access.Entries), len(holders)))
	}
	return problems
}

// stateFileProblems returns what is wrong with the permissions of something in the
// state folder: only the system and the administrators may be in them.
func stateFileProblems(access fileAccess) []string {
	var problems []string
	// An owner may always change the permissions.
	if !isAdministration(access.Owner) {
		problems = append(problems, fmt.Sprintf("its owner is %s", access.Owner))
	}
	for _, entry := range access.Entries {
		if !entry.IsAllowed {
			problems = append(problems, fmt.Sprintf("something is denied to %s: %+v", entry.Holder, entry))
		}
		if !isAdministration(entry.Holder) {
			problems = append(problems, fmt.Sprintf("there is an entry for %s: %+v", entry.Holder, entry))
		}
	}
	return problems
}

// programProblems returns what is wrong with the permissions of the program or of
// its folder: the users must be able to read and run it, and nobody but the
// system, the administrators and Windows' own installer may do more than that, nor
// with what is created in the folder.
func programProblems(access fileAccess) []string {
	var problems []string
	isTrusted := func(holder string) bool { return isAdministration(holder) || holder == trustedInstallerIdentifier }
	if !isTrusted(access.Owner) {
		problems = append(problems, fmt.Sprintf("its owner is %s", access.Owner))
	}
	usersCanRun := false
	for _, entry := range access.Entries {
		isPassedOnOnly := entry.Propagation&inheritOnly != 0
		if !entry.IsAllowed {
			problems = append(problems, fmt.Sprintf("something is denied to %s: %+v", entry.Holder, entry))
			continue
		}
		// Only those who are trusted can create something in the folder.
		if isTrusted(entry.Holder) || isPassedOnOnly && entry.Holder == creatorOwnerIdentifier {
			continue
		}
		var allowedRights int64 = readAndRunRights
		if isPassedOnOnly {
			allowedRights |= passedOnReadAndRunRights
		}
		// .NET's number is negative if the highest of its 32 bits is set.
		if entry.Rights&0xffffffff&^allowedRights != 0 {
			problems = append(problems, fmt.Sprintf("%s may do more than read and run it: %+v", entry.Holder, entry))
		}
		if entry.Holder == usersIdentifier && !isPassedOnOnly && entry.Rights&readAndRunRights == readAndRunRights {
			usersCanRun = true
		}
	}
	if !usersCanRun {
		problems = append(problems, "the users can't read and run it")
	}
	return problems
}

// AC-11: the test of the real installation runs only on a machine that both
// variables call GitHub's own, and only with nothing of Elohim on it. On any other
// it isn't even looked at what is there.
func TestInstallationTestRefusesEveryOtherMachine(test *testing.T) {
	gitHubVariables := map[string]string{"GITHUB_ACTIONS": "true", "RUNNER_ENVIRONMENT": "github-hosted"}
	nothing := func() (installedParts, error) { return installedParts{}, nil }
	if refusal := refuseMachine(func(name string) string { return gitHubVariables[name] }, nothing); refusal != nil {
		test.Errorf("GitHub's machine is refused: %v", refusal)
	}

	for description, variables := range map[string]map[string]string{
		"a PC":                         {},
		"a runner of one's own":        {"GITHUB_ACTIONS": "true", "RUNNER_ENVIRONMENT": "self-hosted"},
		"an unknown runner":            {"GITHUB_ACTIONS": "true"},
		"no GITHUB_ACTIONS":            {"RUNNER_ENVIRONMENT": "github-hosted"},
		"another GITHUB_ACTIONS":       {"GITHUB_ACTIONS": "false", "RUNNER_ENVIRONMENT": "github-hosted"},
		"another case of the variable": {"GITHUB_ACTIONS": "true", "RUNNER_ENVIRONMENT": "GitHub-hosted"},
	} {
		refusal := refuseMachine(func(name string) string { return variables[name] }, func() (installedParts, error) {
			test.Errorf("%s: it was looked at what is installed", description)
			return installedParts{}, nil
		})
		if refusal == nil {
			test.Errorf("%s isn't refused", description)
		}
	}

	for name, parts := range map[string]installedParts{
		"service":       {Services: []windowsService{{}}},
		"process":       {Processes: []agentProcess{{}}},
		"listener":      {Listeners: []portListener{{}}},
		"firewall rule": {FirewallRules: []firewallRule{{}}},
		"event source":  {EventSources: []string{""}},
		"folder":        {Files: []installedFile{{}}},
	} {
		refusal := refuseMachine(func(name string) string { return gitHubVariables[name] }, func() (installedParts, error) { return parts, nil })
		if refusal == nil || !strings.HasSuffix(refusal.Error(), fmt.Sprintf("is here already: %s", name)) {
			test.Errorf("with a %s on the machine the refusal is %v, want one that names it", name, refusal)
		}
	}
	readError := errors.New("no answer")
	refusal := refuseMachine(func(name string) string { return gitHubVariables[name] }, func() (installedParts, error) { return installedParts{}, readError })
	if !errors.Is(refusal, readError) {
		test.Errorf("when the machine can't be read the refusal is %v, want one because of that", refusal)
	}
}

// AC-10: the checks of the permissions accept what an install leaves, and find
// each way in which others could read the state or change the program.
func TestPermissionProblemsAreFound(test *testing.T) {
	const everyone, someUser, applicationPackages = "S-1-1-0", "S-1-5-21-1-2-3-1001", "S-1-15-2-1"
	stateEntry := func(holder string) accessEntry { return accessEntry{holder, true, fullRights, inheritedByAll, 0} }
	fileEntry := func(holder string, rights int64) accessEntry { return accessEntry{holder, true, rights, 0, 0} }
	passedOnEntry := func(holder string, rights int64) accessEntry {
		return accessEntry{holder, true, rights, inheritedByAll, inheritOnly}
	}
	lockedEntries := []accessEntry{stateEntry(systemIdentifier), stateEntry(administratorsIdentifier)}
	programEntries := []accessEntry{
		fileEntry(trustedInstallerIdentifier, fullRights), fileEntry(systemIdentifier, fullRights),
		fileEntry(administratorsIdentifier, fullRights), fileEntry(usersIdentifier, readAndRunRights),
		fileEntry(applicationPackages, readAndRunRights),
		// Those of Program Files for what is created in it, as .NET gives their
		// numbers: GENERIC_ALL, and GENERIC_READ with GENERIC_EXECUTE.
		passedOnEntry(trustedInstallerIdentifier, 0x10000000), passedOnEntry(systemIdentifier, 0x10000000),
		passedOnEntry(administratorsIdentifier, 0x10000000), passedOnEntry(creatorOwnerIdentifier, 0x10000000),
		passedOnEntry(usersIdentifier, -0x60000000), passedOnEntry(applicationPackages, -0x60000000),
	}
	programWith := func(more ...accessEntry) fileAccess {
		return fileAccess{administratorsIdentifier, false, append(more, programEntries...)}
	}
	for name, testCase := range map[string]struct {
		findProblems func(access fileAccess) []string
		access       fileAccess
		wantCount    int
	}{
		"the state folder":             {stateFolderProblems, fileAccess{administratorsIdentifier, true, lockedEntries}, 0},
		"a state folder of the system": {stateFolderProblems, fileAccess{systemIdentifier, true, lockedEntries}, 0},
		"another owner of it":          {stateFolderProblems, fileAccess{someUser, true, lockedEntries}, 1},
		"one that isn't protected":     {stateFolderProblems, fileAccess{systemIdentifier, false, lockedEntries}, 1},
		// Not one of the two, and an entry too many.
		"one for everyone":                  {stateFolderProblems, fileAccess{systemIdentifier, true, append(lockedEntries, stateEntry(everyone))}, 2},
		"one without the administrators":    {stateFolderProblems, fileAccess{systemIdentifier, true, lockedEntries[:1]}, 1},
		"one with the system twice":         {stateFolderProblems, fileAccess{systemIdentifier, true, []accessEntry{lockedEntries[0], lockedEntries[0]}}, 1},
		"one that passes nothing on":        {stateFolderProblems, fileAccess{systemIdentifier, true, []accessEntry{lockedEntries[0], fileEntry(administratorsIdentifier, fullRights)}}, 1},
		"the state file":                    {stateFileProblems, fileAccess{administratorsIdentifier, false, []accessEntry{fileEntry(systemIdentifier, fullRights)}}, 0},
		"a state file that users can read":  {stateFileProblems, fileAccess{administratorsIdentifier, false, []accessEntry{fileEntry(usersIdentifier, 1)}}, 1},
		"another owner of the state file":   {stateFileProblems, fileAccess{someUser, false, nil}, 1},
		"a state file denied to the system": {stateFileProblems, fileAccess{systemIdentifier, false, []accessEntry{{systemIdentifier, false, 1, 0, 0}}}, 1},

		"the program":                               {programProblems, programWith(), 0},
		"a program that others can run":             {programProblems, programWith(fileEntry(everyone, readAndRunRights)), 0},
		"another owner of the program":              {programProblems, fileAccess{someUser, false, programEntries}, 1},
		"a program users can't run":                 {programProblems, fileAccess{systemIdentifier, false, programEntries[:3]}, 1},
		"a program users can only read":             {programProblems, fileAccess{systemIdentifier, false, append(programEntries[:3:3], fileEntry(usersIdentifier, 0x120089))}, 1},
		"one users can only run what is created in": {programProblems, fileAccess{systemIdentifier, false, append(programEntries[:3:3], passedOnEntry(usersIdentifier, readAndRunRights))}, 1},
		"something denied":                          {programProblems, programWith(accessEntry{usersIdentifier, false, 1, 0, 0}), 1},
		"something denied to the system":            {programProblems, programWith(accessEntry{systemIdentifier, false, 1, 0, 0}), 1},
		"something denied in it":                    {programProblems, programWith(accessEntry{usersIdentifier, false, 1, inheritedByAll, inheritOnly}), 1},
		"a program users can write":                 {programProblems, programWith(fileEntry(usersIdentifier, 0x2)), 1},
		"one users can append to":                   {programProblems, programWith(fileEntry(usersIdentifier, 0x4)), 1},
		"one with contents to delete":               {programProblems, programWith(fileEntry(usersIdentifier, 0x40)), 1},
		"one users can delete":                      {programProblems, programWith(fileEntry(usersIdentifier, 0x10000)), 1},
		"permissions users can change":              {programProblems, programWith(fileEntry(usersIdentifier, 0x40000)), 1},
		"an owner users can change":                 {programProblems, programWith(fileEntry(usersIdentifier, 0x80000)), 1},
		"all rights in general":                     {programProblems, programWith(fileEntry(someUser, 0x10000000)), 1},
		// .NET's number for GENERIC_READ is negative.
		"rights in a negative number":                 {programProblems, programWith(fileEntry(someUser, -0x80000000)), 1},
		"a folder that passes on all rights to users": {programProblems, programWith(passedOnEntry(usersIdentifier, fullRights)), 1},
		"one that passes on all rights in general":    {programProblems, programWith(passedOnEntry(someUser, 0x10000000)), 1},
		"one that passes on writing in general":       {programProblems, programWith(passedOnEntry(someUser, 0x40000000)), 1},
		"one that passes on every bit":                {programProblems, programWith(passedOnEntry(everyone, -1)), 1},
		"one with rights for its creator itself":      {programProblems, programWith(fileEntry(creatorOwnerIdentifier, fullRights)), 1},
	} {
		if problems := testCase.findProblems(testCase.access); len(problems) != testCase.wantCount {
			test.Errorf("%s has the problems %q, want %d", name, problems, testCase.wantCount)
		}
	}
}

// AC-10: before the removal every kind of part must be there, and none after it.
func TestEveryKindOfPartIsTold(test *testing.T) {
	allKinds := []string{"service", "process", "listener", "firewall rule", "event source", "folder"}
	if present, missing := (installedParts{}).split(); len(present) != 0 || !reflect.DeepEqual(missing, allKinds) {
		test.Errorf("on a clean machine there are %q and not %q, want all to be missing", present, missing)
	}
	everything := installedParts{
		Services: []windowsService{{}}, Processes: []agentProcess{{}}, Listeners: []portListener{{}},
		FirewallRules: []firewallRule{{}}, EventSources: []string{""}, Files: []installedFile{{}},
	}
	if present, missing := everything.split(); len(missing) != 0 || !reflect.DeepEqual(present, allKinds) {
		test.Errorf("with everything installed there are %q and not %q, want all to be there", present, missing)
	}
}
