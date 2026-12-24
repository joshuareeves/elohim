package agent

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"elohim/internal/shared/agentprotocol"
	"elohim/internal/shared/distribution"
)

const (
	// maximumProgramBytes is the largest program that is downloaded, the same
	// as in the installers.
	maximumProgramBytes = 200 << 20
	// answerTimeout is how long the distribution point may take to begin its
	// answer, redirects included. The time limit of the whole update ends a
	// download that is too slow after that.
	answerTimeout = 30 * time.Second
	// moveTimeout and moveInterval are for how long and how often moving the
	// new program into place is tried on Windows, where a virus scanner holds
	// a new file for a moment.
	moveTimeout  = 5 * time.Second
	moveInterval = 100 * time.Millisecond
	// putBackInterval is the wait between two attempts to put the old program
	// back on Windows.
	putBackInterval = time.Second
	// programMode lets every user run the agent's program, and only its owner
	// change it, as the Linux installer sets it.
	programMode = 0o755
)

// ErrReplaced is what Run returns when an update has put a new program in the
// agent's place.
var ErrReplaced = errors.New("an update has replaced the agent's program")

// nativeInstaller installs updates for an agent that the service manager runs
// from its own program file: it puts the release's program in that file's
// place and has the agent end, so that the service manager starts the new
// version. Make one with newNativeInstaller. Only one update may run at a
// time, which Updater sees to.
//
// What differs on Windows is decided by operatingSystem, not by the build, so
// that the tests on Linux reach it.
type nativeInstaller struct {
	// program is the file that this process runs from.
	program string
	// operatingSystem is a GOOS value.
	operatingSystem string
	// checkRestartable returns why nothing would start this process again
	// after it exits, or nil.
	checkRestartable func() error
	// client downloads the program. Each download uses a copy with a redirect
	// policy of its own.
	client       *http.Client
	maximumBytes int64
	// createFile makes the temporary file: createNewFile outside tests.
	createFile func(path string) (*os.File, error)
	// rename is os.Rename outside tests.
	rename func(from, to string) error
	// notifyReplaced makes the agent end. It is called once the new program is
	// in place, and must not wait for that end, which waits for the update.
	notifyReplaced func()
	logger         *slog.Logger
}

// newNativeInstaller returns the installer for the program of this process.
// It fails only if the system doesn't say which file that is.
func newNativeInstaller(notifyReplaced func(), logger *slog.Logger) (*nativeInstaller, error) {
	program, programError := os.Executable()
	if programError != nil {
		return nil, fmt.Errorf("finding the agent's own program: %w", programError)
	}
	return &nativeInstaller{
		program: program, operatingSystem: runtime.GOOS, checkRestartable: checkRestartable,
		client: &http.Client{}, maximumBytes: maximumProgramBytes,
		createFile: createNewFile, rename: os.Rename, notifyReplaced: notifyReplaced, logger: logger,
	}, nil
}

// createNewFile creates a file that only its owner may read, and fails if
// there is anything at path.
func createNewFile(path string) (*os.File, error) {
	return os.OpenFile(filepath.Clean(path), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
}

// newProgram is the temporary file that an update is downloaded to. It has
// one name, so an agent that dies leaves one file at most, and one that the
// removal (spec m1/install-bundles) knows.
func (installer *nativeInstaller) newProgram() string {
	if installer.operatingSystem == "windows" {
		return installer.program + ".new"
	}
	return installer.program + ".new.update"
}

// oldProgram is where a running program is renamed to on Windows.
func (installer *nativeInstaller) oldProgram() string {
	return installer.program + ".old"
}

// removeOldProgram deletes the program that the last update replaced, which
// Windows doesn't allow while it runs. Call it when the agent starts. It does
// nothing on Linux, and nothing unless this is the service: a program started
// by hand leaves what is beside it alone. A failure is only logged, since the
// next update tries again.
func (installer *nativeInstaller) removeOldProgram() {
	if installer.operatingSystem != "windows" {
		return
	}
	if restartError := installer.checkRestartable(); restartError != nil {
		// Not a warning: it's the ordinary case of an agent started by hand.
		installer.logger.Info("not looking for a program that an update replaced", "reason", restartError)
		return
	}
	if removeError := removeIfThere(installer.oldProgram()); removeError != nil {
		installer.logger.Warn("the program that an update replaced couldn't be deleted", "error", removeError)
	}
}

// removeIfThere deletes a file, and succeeds if there is none.
func removeIfThere(path string) error {
	if removeError := os.Remove(path); removeError != nil && !errors.Is(removeError, os.ErrNotExist) {
		return removeError
	}
	return nil
}

// install is the InstallUpdate of a native agent.
func (installer *nativeInstaller) install(ctx context.Context, update Update) error {
	if restartError := installer.checkRestartable(); restartError != nil {
		return &UpdateError{Failure: agentprotocol.UpdateFailure_UPDATE_FAILURE_NOT_RESTARTABLE, Cause: restartError}
	}
	if installer.operatingSystem == "windows" {
		if removeError := removeIfThere(installer.oldProgram()); removeError != nil {
			return &UpdateError{
				Failure: agentprotocol.UpdateFailure_UPDATE_FAILURE_OLD_PROGRAM_NOT_REMOVED,
				Cause:   fmt.Errorf("deleting the program that an earlier update replaced: %w", removeError),
			}
		}
	}
	// What an agent that died during an update left.
	if removeError := removeIfThere(installer.newProgram()); removeError != nil {
		return fileWriteFailed(removeError)
	}
	installError := installer.fetch(ctx, update)
	if installError == nil {
		installError = installer.swap(ctx)
	}
	if installError != nil {
		return errors.Join(installError, removeIfThere(installer.newProgram()))
	}
	installer.notifyReplaced()
	return nil
}

func fileWriteFailed(cause error) *UpdateError {
	return &UpdateError{Failure: agentprotocol.UpdateFailure_UPDATE_FAILURE_FILE_WRITE_FAILED, Cause: fmt.Errorf("writing the new program: %w", cause)}
}

func downloadFailed(cause error) *UpdateError {
	return &UpdateError{Failure: agentprotocol.UpdateFailure_UPDATE_FAILURE_DOWNLOAD_FAILED, Cause: fmt.Errorf("downloading the new program: %w", cause)}
}

// fetch downloads update's program to the temporary file and checks it. When
// it returns nil the file is on the disk as it has to be in the end, and
// closed. After an error the file may be there.
func (installer *nativeInstaller) fetch(ctx context.Context, update Update) (fetchError error) {
	file, createError := installer.createFile(installer.newProgram())
	if createError != nil {
		return fileWriteFailed(createError)
	}
	defer func() {
		if closeError := file.Close(); closeError != nil && fetchError == nil {
			fetchError = fileWriteFailed(closeError)
		}
	}()
	programHash := sha256.New()
	if downloadError := installer.download(ctx, update, io.MultiWriter(programWriter{file}, programHash)); downloadError != nil {
		return downloadError
	}
	downloadedSHA256 := hex.EncodeToString(programHash.Sum(nil))
	if subtle.ConstantTimeCompare([]byte(downloadedSHA256), []byte(update.Artifact.SHA256)) != 1 {
		return &UpdateError{
			Failure: agentprotocol.UpdateFailure_UPDATE_FAILURE_HASH_MISMATCH,
			Cause:   fmt.Errorf("the downloaded file's SHA-256 is %s, but the release's is %s", downloadedSHA256, update.Artifact.SHA256),
		}
	}
	// On Windows the file has the permissions of the folder it's in.
	if installer.operatingSystem != "windows" {
		if modeError := file.Chmod(programMode); modeError != nil {
			return fileWriteFailed(modeError)
		}
	}
	// Otherwise a power loss soon after the swap could leave an empty program.
	if syncError := file.Sync(); syncError != nil {
		return fileWriteFailed(syncError)
	}
	return nil
}

// programWriter writes a download to the temporary file. Its errors tell a disk
// that is full from a connection that broke off.
type programWriter struct {
	file *os.File
}

func (writer programWriter) Write(content []byte) (int, error) {
	count, writeError := writer.file.Write(content)
	if writeError != nil {
		return count, fileWriteFailed(writeError)
	}
	return count, nil
}

// download writes the file that update names to output, and fails if that is
// more than maximumBytes.
func (installer *nativeInstaller) download(ctx context.Context, update Update, output io.Writer) error {
	downloadContext, endDownload := context.WithCancelCause(ctx)
	defer endDownload(nil)
	answerTimer := time.AfterFunc(answerTimeout, func() {
		endDownload(fmt.Errorf("the distribution point didn't answer within %v", answerTimeout))
	})
	defer answerTimer.Stop()
	// Nothing in it needs escaping: each part was checked against a pattern.
	fileURL := fmt.Sprintf("%s/v%s/%s", update.ReleaseFilesURL, update.Version, update.Artifact.FileName)
	request, requestError := http.NewRequestWithContext(downloadContext, http.MethodGet, fileURL, nil)
	if requestError != nil {
		return downloadFailed(requestError)
	}
	client := *installer.client
	client.CheckRedirect = distribution.RedirectPolicy(update.ReleaseFilesURL, update.ReleaseRedirectServers)
	response, getError := client.Do(request)
	answerTimer.Stop()
	if refused, isRefused := errors.AsType[*distribution.RedirectRefusedError](getError); isRefused {
		return &UpdateError{Failure: agentprotocol.UpdateFailure_UPDATE_FAILURE_REDIRECT_REFUSED, Cause: refused}
	}
	if getError != nil {
		return downloadFailed(distribution.WithoutURL(getError))
	}
	defer func() {
		// Only read from: a failed close loses nothing.
		_ = response.Body.Close()
	}()
	if response.StatusCode != http.StatusOK {
		return downloadFailed(fmt.Errorf("the distribution point answered HTTP %d", response.StatusCode))
	}
	tooLarge := &UpdateError{
		Failure: agentprotocol.UpdateFailure_UPDATE_FAILURE_DOWNLOAD_TOO_LARGE,
		Cause:   fmt.Errorf("the download is over %d bytes, far more than the agent is", installer.maximumBytes),
	}
	if response.ContentLength > installer.maximumBytes {
		return tooLarge
	}
	size, copyError := io.Copy(output, io.LimitReader(response.Body, installer.maximumBytes+1))
	if _, isWriteError := errors.AsType[*UpdateError](copyError); isWriteError {
		return copyError
	}
	// One that ended with ctx can look like a whole file, or like a connection
	// that broke off.
	if endError := ctx.Err(); endError != nil {
		return downloadFailed(endError)
	}
	if copyError != nil {
		return downloadFailed(copyError)
	}
	if size > installer.maximumBytes {
		return tooLarge
	}
	return nil
}

// swap puts the checked new program in the running one's place. After an
// error that one is where it was.
func (installer *nativeInstaller) swap(ctx context.Context) error {
	if endError := ctx.Err(); endError != nil {
		return fmt.Errorf("the update ended before the swap: %w", endError)
	}
	if installer.operatingSystem == "windows" {
		return installer.swapInTwoSteps(ctx)
	}
	if renameError := installer.rename(installer.newProgram(), installer.program); renameError != nil {
		return swapFailed(renameError)
	}
	if syncError := syncDirectory(filepath.Dir(installer.program)); syncError != nil {
		// The new program is in place, so the update goes on.
		installer.logger.Warn("the updated program may be gone again after a power loss", "error", syncError)
	}
	return nil
}

func swapFailed(cause error) *UpdateError {
	return &UpdateError{Failure: agentprotocol.UpdateFailure_UPDATE_FAILURE_SWAP_FAILED, Cause: fmt.Errorf("putting the new program in place: %w", cause)}
}

// swapInTwoSteps is the swap on Windows, which doesn't replace a program that
// runs but does rename it. Between the two steps there is no program for the
// service to start, so from the first step on this ends only once there is
// one again: the new one, or the old one put back.
func (installer *nativeInstaller) swapInTwoSteps(ctx context.Context) error {
	if renameError := installer.rename(installer.program, installer.oldProgram()); renameError != nil {
		return swapFailed(renameError)
	}
	moveError := installer.moveIntoPlace(ctx)
	if moveError == nil {
		return nil
	}
	installer.putBack()
	return swapFailed(moveError)
}

// moveIntoPlace moves the new program to the running one's path, which is
// free. It tries for moveTimeout, or until ctx ends.
func (installer *nativeInstaller) moveIntoPlace(ctx context.Context) error {
	timeoutContext, cancelTimeout := context.WithTimeout(ctx, moveTimeout)
	defer cancelTimeout()
	ticker := time.NewTicker(moveInterval)
	defer ticker.Stop()
	for {
		renameError := installer.rename(installer.newProgram(), installer.program)
		if renameError == nil {
			return nil
		}
		select {
		case <-ticker.C:
		case <-timeoutContext.Done():
			// With ctx's end, if that is the reason: then it's what the hub is told.
			return errors.Join(renameError, ctx.Err())
		}
	}
}

// putBack moves the old program back to its path. It goes on until there is a
// program at that path, also when the agent is asked to stop: an agent that
// ended before couldn't be started again.
func (installer *nativeInstaller) putBack() {
	for attempt := 1; ; attempt++ {
		// One that isn't ours is an installer's, and stays.
		if _, inspectError := os.Lstat(installer.program); inspectError == nil {
			return
		}
		renameError := installer.rename(installer.oldProgram(), installer.program)
		if renameError == nil {
			installer.logger.Info("the old program is back in its place", "attempts", attempt)
			return
		}
		if attempt == 1 {
			installer.logger.Error("there is no program for the service to start, because the old one couldn't be put back; trying until it can",
				"path", installer.program, "error", renameError)
		}
		time.Sleep(putBackInterval)
	}
}
