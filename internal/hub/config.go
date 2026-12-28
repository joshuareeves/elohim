// Package hub wires the hub process together: bootstrap configuration, the
// main database, and the HTTPS server, from startup to graceful shutdown.
package hub

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"path/filepath"
	"strconv"
	"strings"
)

// defaultListenAddress is loopback-only, so that a hub isn't reachable from the
// network until whoever runs it says so.
const defaultListenAddress = "127.0.0.1:8443"

// containerPackaging is the one value of ELOHIM_PACKAGING. The hub's image sets it.
const containerPackaging = "container"

// linuxMountTable is where Linux lists the mounts that a process sees.
const linuxMountTable = "/proc/self/mountinfo"

// linuxBlockDevices is where Linux has a link for each disk and partition, named after its
// device number.
const linuxBlockDevices = "/sys/dev/block"

// logLevels are the accepted log level names. slog's own parser also takes
// forms like "INFO+2", which aren't part of the documented setting.
var logLevels = map[string]slog.Level{
	"debug": slog.LevelDebug,
	"info":  slog.LevelInfo,
	"warn":  slog.LevelWarn,
	"error": slog.LevelError,
}

// Config is the hub's bootstrap configuration: only what it needs before it
// can open its database. Everything else is a setting stored in the database.
type Config struct {
	// DataDirectory holds elohim.db and its snapshots. Always absolute.
	DataDirectory string
	// MasterKeyFile is the vault's master key file: generated there on first
	// start, or mounted by the operator. Always absolute.
	MasterKeyFile string
	// BackupDirectory is the folder that the hub puts its backups into, and never creates.
	// It's absolute, or empty if there is none. In the container it counts only if something
	// is mounted for it (backup.StateNotSetUp).
	BackupDirectory string
	// ListenAddress is the host:port the HTTPS server binds.
	ListenAddress string
	// LogLevel is the minimum level logged.
	LogLevel slog.Level
	// InContainer is whether the hub runs in the container of its image, where it
	// refuses to start unless its data and its master key outlive the container.
	InContainer bool
	// MountTable is the file that says what is mounted, and BlockDevices the folder that says
	// which disk a partition belongs to. LoadConfig always sets Linux's.
	MountTable, BlockDevices string
}

// LoadConfig reads the bootstrap configuration from environment variables
// (through lookupEnvironment, e.g. os.Getenv) and command-line flags
// (arguments, without the program name).
// A flag overrides its environment variable; an empty variable counts as
// unset. Usage text for -help and flag errors goes to usageOutput.
//
// It returns flag.ErrHelp when help was requested, and otherwise an error
// naming the setting at fault. An argument that isn't expected, which is neither
// a flag nor a flag's value, is never repeated in an error, here or for another
// command: people paste passwords into the wrong place. A new bootstrap value is
// added here, as an ELOHIM_* variable with a matching flag. Only ELOHIM_PACKAGING
// has none: the hub's image sets it, and it isn't for a user to choose, so the
// usage text doesn't have it either.
func LoadConfig(arguments []string, lookupEnvironment func(string) string, usageOutput io.Writer) (Config, error) {
	flags := flag.NewFlagSet("elohim-hub", flag.ContinueOnError)
	flags.SetOutput(usageOutput)
	// Environment values are the flags' defaults, which is what makes a
	// flag override its variable.
	dataDirectory := flags.String("data-dir", lookupEnvironment("ELOHIM_DATA_DIR"),
		"directory for the hub's databases, created if missing (env ELOHIM_DATA_DIR, required)")
	listenAddress := flags.String("listen", valueOr(lookupEnvironment("ELOHIM_LISTEN"), defaultListenAddress),
		"host:port to serve HTTPS on (env ELOHIM_LISTEN)")
	logLevel := flags.String("log-level", valueOr(lookupEnvironment("ELOHIM_LOG_LEVEL"), "info"),
		"debug, info, warn or error (env ELOHIM_LOG_LEVEL)")
	masterKeyFile := flags.String("master-key-file", lookupEnvironment("ELOHIM_MASTER_KEY_FILE"),
		"the vault's master key file, generated on first start if missing (env ELOHIM_MASTER_KEY_FILE, default <data dir>/master.key)")
	backupDirectory := flags.String("backup-dir", lookupEnvironment("ELOHIM_BACKUP_DIR"),
		"folder for the hub's backups, on another disk or a network share, never created by the hub; without it the hub can't make any (env ELOHIM_BACKUP_DIR)")
	if parseError := flags.Parse(arguments); parseError != nil {
		return Config{}, parseError
	}
	if flags.NArg() > 0 {
		return Config{}, errors.New("unexpected argument: settings are flags or ELOHIM_* variables, and a command comes before its flags")
	}

	absoluteDataDirectory, absoluteMasterKeyFile, pathsError := absolutePaths(*dataDirectory, *masterKeyFile)
	if pathsError != nil {
		return Config{}, pathsError
	}
	absoluteBackupDirectory, backupDirectoryError := absoluteBackupPath(*backupDirectory)
	if backupDirectoryError != nil {
		return Config{}, backupDirectoryError
	}
	if listenError := checkListenAddress(*listenAddress); listenError != nil {
		return Config{}, fmt.Errorf("ELOHIM_LISTEN (--listen) %q: %w", *listenAddress, listenError)
	}
	level, knownLevel := logLevels[strings.ToLower(*logLevel)]
	if !knownLevel {
		return Config{}, fmt.Errorf("ELOHIM_LOG_LEVEL (--log-level) %q: must be debug, info, warn or error", *logLevel)
	}
	inContainer, packagingError := isInContainer(lookupEnvironment)
	if packagingError != nil {
		return Config{}, packagingError
	}

	return Config{
		DataDirectory: absoluteDataDirectory, MasterKeyFile: absoluteMasterKeyFile, BackupDirectory: absoluteBackupDirectory,
		ListenAddress: *listenAddress, LogLevel: level,
		InContainer: inContainer, MountTable: linuxMountTable, BlockDevices: linuxBlockDevices,
	}, nil
}

// TLSResetConfig is what ResetTLSCertificate needs to find the hub's data.
type TLSResetConfig struct {
	// DataDirectory is the hub's data folder. Always absolute.
	DataDirectory string
	// MasterKeyFile is the hub's master key file. Always absolute.
	MasterKeyFile string
}

// LoadTLSResetConfig is LoadConfig for the command "tls reset", with arguments
// after its name. It has only the two settings of TLSResetConfig, the same as
// the hub's; the hub's other variables may be set, as they are in its
// container, and don't matter, but their flags are refused.
func LoadTLSResetConfig(arguments []string, lookupEnvironment func(string) string, usageOutput io.Writer) (TLSResetConfig, error) {
	flags := flag.NewFlagSet("elohim-hub tls reset", flag.ContinueOnError)
	flags.SetOutput(usageOutput)
	dataDirectory := flags.String("data-dir", lookupEnvironment("ELOHIM_DATA_DIR"),
		"the hub's data folder, which must exist (env ELOHIM_DATA_DIR, required)")
	masterKeyFile := flags.String("master-key-file", lookupEnvironment("ELOHIM_MASTER_KEY_FILE"),
		"the hub's master key file, which must exist (env ELOHIM_MASTER_KEY_FILE, default <data dir>/master.key)")
	if parseError := flags.Parse(arguments); parseError != nil {
		return TLSResetConfig{}, parseError
	}
	if flags.NArg() > 0 {
		return TLSResetConfig{}, errors.New("unexpected argument: settings are flags or ELOHIM_* variables")
	}
	absoluteDataDirectory, absoluteMasterKeyFile, pathsError := absolutePaths(*dataDirectory, *masterKeyFile)
	if pathsError != nil {
		return TLSResetConfig{}, pathsError
	}
	return TLSResetConfig{DataDirectory: absoluteDataDirectory, MasterKeyFile: absoluteMasterKeyFile}, nil
}

// LoginAllowConfig is what AllowSignIns needs.
type LoginAllowConfig struct {
	// DataDirectory is the hub's data folder. Always absolute.
	DataDirectory string
	// Address is the IP address to allow, in the form in which the hub records its
	// callers' addresses.
	Address string
}

// LoadLoginAllowConfig is LoadConfig for the command "login allow", with arguments
// after its name: the address, and before or after it the flag for the hub's data
// folder, the only setting it needs. It returns an error for anything that isn't
// one IP address, such as a network or a host name.
func LoadLoginAllowConfig(arguments []string, lookupEnvironment func(string) string, usageOutput io.Writer) (LoginAllowConfig, error) {
	flags := flag.NewFlagSet("elohim-hub login allow <address>", flag.ContinueOnError)
	flags.SetOutput(usageOutput)
	dataDirectory := flags.String("data-dir", lookupEnvironment("ELOHIM_DATA_DIR"),
		"the hub's data folder, which must exist (env ELOHIM_DATA_DIR, required)")
	if parseError := flags.Parse(arguments); parseError != nil {
		return LoginAllowConfig{}, parseError
	}
	if flags.NArg() == 0 {
		return LoginAllowConfig{}, errors.New("no address given: name the IP address to allow, the one that the sign-in page shows")
	}
	// Parse stops at the address, so what follows it is parsed on its own.
	typedAddress := flags.Arg(0)
	if parseError := flags.Parse(flags.Args()[1:]); parseError != nil {
		return LoginAllowConfig{}, parseError
	}
	if flags.NArg() > 0 {
		return LoginAllowConfig{}, errors.New("unexpected argument: give one address")
	}
	address, addressError := netip.ParseAddr(typedAddress)
	if addressError != nil {
		return LoginAllowConfig{}, errors.New("the address given isn't an IP address, such as 192.0.2.7 or 2001:db8::7")
	}
	// It needs no master key, so that file's path isn't used.
	absoluteDataDirectory, _, pathsError := absolutePaths(*dataDirectory, "")
	if pathsError != nil {
		return LoginAllowConfig{}, pathsError
	}
	return LoginAllowConfig{DataDirectory: absoluteDataDirectory, Address: address.Unmap().WithZone("").String()}, nil
}

// LoginResetConfig is what ResetPassword and ResetSecondFactor need.
type LoginResetConfig struct {
	// DataDirectory is the hub's data folder. Always absolute.
	DataDirectory string
	// Username is what was given as the user's, or "" for nothing. It may be anything,
	// also a password that was pasted into the wrong place.
	Username string
}

// errUnexpectedArgument is returned for what a command that resets something doesn't
// take. It doesn't repeat it, for the reason that LoginResetConfig.Username has.
var errUnexpectedArgument = errors.New("unexpected flag or argument: give one username and, unless ELOHIM_DATA_DIR is set, --data-dir with the hub's data folder")

// LoadLoginResetConfig is LoadConfig for the commands "login reset-password" and "login
// reset-second-factor", with commandName as the one it's for and arguments after its
// name: the username, and before or after it the flag for the hub's data folder, the only
// setting they need. Without a username it returns no error: the reset then says which
// there are.
func LoadLoginResetConfig(
	commandName string, arguments []string, lookupEnvironment func(string) string, usageOutput io.Writer,
) (LoginResetConfig, error) {
	flags := flag.NewFlagSet(fmt.Sprintf("elohim-hub %s <username>", commandName), flag.ContinueOnError)
	flags.SetOutput(io.Discard) // its errors repeat what was typed
	dataDirectory := flags.String("data-dir", lookupEnvironment("ELOHIM_DATA_DIR"),
		"the hub's data folder, which must exist (env ELOHIM_DATA_DIR, required)")
	var username string
	parseError := flags.Parse(arguments)
	if parseError == nil && flags.NArg() > 0 {
		// Parse stops at the username, so what follows it is parsed on its own.
		username = flags.Arg(0)
		parseError = flags.Parse(flags.Args()[1:])
	}
	if errors.Is(parseError, flag.ErrHelp) {
		flags.SetOutput(usageOutput)
		flags.Usage()
		if _, writeError := fmt.Fprintln(usageOutput, "Put -- before a username that begins with a hyphen."); writeError != nil {
			return LoginResetConfig{}, fmt.Errorf("writing the help: %w", writeError)
		}
		return LoginResetConfig{}, flag.ErrHelp
	}
	if parseError != nil || flags.NArg() > 0 {
		return LoginResetConfig{}, errUnexpectedArgument
	}
	// It needs no master key, so that file's path isn't used.
	absoluteDataDirectory, _, pathsError := absolutePaths(*dataDirectory, "")
	if pathsError != nil {
		return LoginResetConfig{}, pathsError
	}
	return LoginResetConfig{DataDirectory: absoluteDataDirectory, Username: username}, nil
}

// absolutePaths returns the settings for the data folder and the master key
// file as absolute paths, with the key file's default if that one is empty.
func absolutePaths(dataDirectory, masterKeyFile string) (absoluteDataDirectory, absoluteMasterKeyFile string, pathsError error) {
	if dataDirectory == "" {
		return "", "", errors.New("ELOHIM_DATA_DIR (--data-dir) is required")
	}
	absoluteDataDirectory, dataDirectoryError := filepath.Abs(dataDirectory)
	if dataDirectoryError != nil {
		return "", "", fmt.Errorf("ELOHIM_DATA_DIR (--data-dir) %q: %w", dataDirectory, dataDirectoryError)
	}
	if masterKeyFile == "" {
		return absoluteDataDirectory, filepath.Join(absoluteDataDirectory, "master.key"), nil
	}
	absoluteMasterKeyFile, masterKeyFileError := filepath.Abs(masterKeyFile)
	if masterKeyFileError != nil {
		return "", "", fmt.Errorf("ELOHIM_MASTER_KEY_FILE (--master-key-file) %q: %w", masterKeyFile, masterKeyFileError)
	}
	return absoluteDataDirectory, absoluteMasterKeyFile, nil
}

// RestoreConfig is what ListRestorable, RestoreData and DeleteReplacedData need.
type RestoreConfig struct {
	// Hub has the hub's settings for its folders and its container, and not ListenAddress and
	// LogLevel, which the command doesn't take.
	Hub Config
	// Name is what was given as the name of what is to be restored, or "" for nothing. It may be
	// anything, also a master key that was pasted into the wrong place.
	Name string
	// DeletesReplacedData is whether the replaced data is to be deleted. Name is empty then.
	DeletesReplacedData bool
}

// LoadRestoreConfig is LoadConfig for the command "restore", with arguments after its name: the
// name of what is to be restored, and before or after it the flags for the hub's folders, or the one
// for deleting the replaced data. Without a name it returns no error: the command then says what there
// is. It returns flag.ErrHelp for -help, once the flags are written to usageOutput.
// The error about an unexpected argument doesn't repeat it, since it may be a key.
func LoadRestoreConfig(arguments []string, lookupEnvironment func(string) string, usageOutput io.Writer) (RestoreConfig, error) {
	flags := flag.NewFlagSet("elohim-hub restore <name>", flag.ContinueOnError)
	flags.SetOutput(io.Discard) // its errors repeat what was typed
	dataDirectory := flags.String("data-dir", lookupEnvironment("ELOHIM_DATA_DIR"),
		"the hub's data folder, which must exist (env ELOHIM_DATA_DIR, required)")
	masterKeyFile := flags.String("master-key-file", lookupEnvironment("ELOHIM_MASTER_KEY_FILE"),
		"the hub's master key file, which may be missing (env ELOHIM_MASTER_KEY_FILE, default <data dir>/master.key)")
	backupDirectory := flags.String("backup-dir", lookupEnvironment("ELOHIM_BACKUP_DIR"),
		"folder with the hub's backups (env ELOHIM_BACKUP_DIR)")
	deletesReplacedData := flags.Bool("delete-replaced", false,
		"delete the data that the last restore replaced, which can't be restored any more then")
	var name string
	parseError := flags.Parse(arguments)
	if parseError == nil && flags.NArg() > 0 {
		// Parse stops at the name, so what follows it is parsed on its own.
		name = flags.Arg(0)
		parseError = flags.Parse(flags.Args()[1:])
	}
	if errors.Is(parseError, flag.ErrHelp) {
		flags.SetOutput(usageOutput)
		flags.Usage()
		return RestoreConfig{}, flag.ErrHelp
	}
	if parseError != nil || flags.NArg() > 0 || (name != "" && *deletesReplacedData) {
		return RestoreConfig{}, errors.New("unexpected flag or argument: give one name from the list, or --delete-replaced, or nothing for the list. The hub's folders are flags or ELOHIM_* variables")
	}
	absoluteDataDirectory, absoluteMasterKeyFile, pathsError := absolutePaths(*dataDirectory, *masterKeyFile)
	if pathsError != nil {
		return RestoreConfig{}, pathsError
	}
	absoluteBackupDirectory, backupDirectoryError := absoluteBackupPath(*backupDirectory)
	if backupDirectoryError != nil {
		return RestoreConfig{}, backupDirectoryError
	}
	inContainer, packagingError := isInContainer(lookupEnvironment)
	if packagingError != nil {
		return RestoreConfig{}, packagingError
	}
	return RestoreConfig{
		Hub: Config{
			DataDirectory: absoluteDataDirectory, MasterKeyFile: absoluteMasterKeyFile, BackupDirectory: absoluteBackupDirectory,
			InContainer: inContainer, MountTable: linuxMountTable, BlockDevices: linuxBlockDevices,
		},
		Name: name, DeletesReplacedData: *deletesReplacedData,
	}, nil
}

// absoluteBackupPath returns the setting for the folder of the backups as an absolute path, or
// "" if there is none.
func absoluteBackupPath(backupDirectory string) (string, error) {
	if backupDirectory == "" {
		return "", nil
	}
	absoluteDirectory, directoryError := filepath.Abs(backupDirectory)
	if directoryError != nil {
		return "", fmt.Errorf("ELOHIM_BACKUP_DIR (--backup-dir) %q: %w", backupDirectory, directoryError)
	}
	return absoluteDirectory, nil
}

// isInContainer reports whether the program runs in the container of the hub's image, which
// says so.
func isInContainer(lookupEnvironment func(string) string) (bool, error) {
	packaging := lookupEnvironment("ELOHIM_PACKAGING")
	if packaging != "" && packaging != containerPackaging {
		return false, fmt.Errorf("ELOHIM_PACKAGING %q: must be %s, as the hub's image sets it, or not be set", packaging, containerPackaging)
	}
	return packaging == containerPackaging, nil
}

func valueOr(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

// checkListenAddress accepts host:port with a numeric port. An empty host
// means every interface. Whether the host resolves is left to the listener.
func checkListenAddress(address string) error {
	_, port, splitError := net.SplitHostPort(address)
	if splitError != nil {
		return fmt.Errorf("not a host:port address: %w", splitError)
	}
	if _, portError := strconv.ParseUint(port, 10, 16); portError != nil {
		return fmt.Errorf("port %q is not a number from 0 to 65535", port)
	}
	return nil
}
