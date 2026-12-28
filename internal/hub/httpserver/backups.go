package httpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	"elohim/internal/hub/accounts"
	"elohim/internal/hub/backup"
	"elohim/internal/hub/backupruns"
	"elohim/internal/hub/restore"
)

// dataNameField is the name of the field with what is to be restored.
const dataNameField = "name"

// busyDetail is what is said when a backup, a restore or a deletion goes on already.
const busyDetail = "Another backup or restore is running. Try again when it has ended."

// folderStates has the API's name for each state of the folder of the backups.
var folderStates = map[backup.State]BackupFolderState{
	backup.StateNotSetUp: NotSetUp, backup.StateMissing: Missing, backup.StateUnanswered: Unanswered,
	backup.StateUnreadable: Unreadable, backup.StateReadOnly: ReadOnly, backup.StateUsable: Writable,
}

// GetBackups answers with everything that the page for backups shows. What is wrong with the folder of
// the backups is in the answer.
func (operations operations) GetBackups(ctx context.Context, _ GetBackupsRequestObject) (GetBackupsResponseObject, error) {
	status, statusError := operations.backups.Status(ctx)
	if statusError != nil {
		return nil, statusError
	}
	return GetBackups200JSONResponse(newBackupsAnswer(status)), nil
}

func newBackupsAnswer(status backupruns.Status) Backups {
	answer := Backups{
		IsHubInContainer: status.InContainer, HubUserId: os.Geteuid(), Folder: newBackupFolder(status.Folder),
		HasMoreBackups: status.Folder.Listing.HasMore, IsListOld: status.Folder.IsListingOld, MetricHistorySize: status.HistorySize,
	}
	answer.Backups, answer.LastBackupAt = newBackups(status.Folder.Listing.Backups, status.MasterKeyID)
	answer.UnreadableFiles = make([]UnreadableBackup, 0, len(status.Folder.Listing.Unreadable))
	for _, file := range status.Folder.Listing.Unreadable {
		answer.UnreadableFiles = append(answer.UnreadableFiles, UnreadableBackup{Name: file.Name, Reason: file.ReadError.Error()})
	}
	if run := status.Current; run != nil {
		answer.Current = &BackupRun{Kind: BackupRunKind(run.Kind), StartedAt: run.StartedAt.UTC(), RestoredName: unlessEmpty(run.DataName)}
	}
	if status.LastFailure != nil {
		answer.LastFailure = newBackupFailure(*status.LastFailure)
	}
	switch {
	case status.ReplacedError == nil:
		answer.ReplacedData = newReplacedData(status.ReplacedData, status.ReplacedRestorableError)
	case !errors.Is(status.ReplacedError, restore.ErrNoReplacedData):
		answer.ReplacedDataProblem = new(status.ReplacedError.Error())
	}
	return answer
}

// fileSystemPattern matches the names of file systems that are given out. The name is from Linux's
// mount table, where whoever mounts a share can have a part of it.
var fileSystemPattern = regexp.MustCompile(`^[0-9A-Za-z._-]{1,32}$`)

func newBackupFolder(view backup.View) BackupFolder {
	folder := BackupFolder{State: folderStates[view.State], IsOnDataDisk: view.IsOnDataDisk, IsStuck: view.IsStuck}
	if view.Reason != nil {
		folder.Reason, folder.IsPermissionMissing = new(view.Reason.Error()), errors.Is(view.Reason, fs.ErrPermission)
	}
	if fileSystemPattern.MatchString(view.FileSystem) {
		folder.FileSystem = &view.FileSystem
	}
	if view.HasFreeSize {
		folder.FreeSize = &view.FreeSize
	}
	return folder
}

// newBackups returns the backups for the answer, and the time of the newest one that is complete and was
// made with the master key that has this ID, or nil.
func newBackups(files []backup.File, masterKeyID string) (backups []Backup, lastBackupAt *time.Time) {
	backups = make([]Backup, 0, len(files))
	for _, file := range files {
		listed := Backup{
			Name: file.Name, CreatedAt: file.Manifest.CreatedAt, HubVersion: file.Manifest.HubVersion, Size: file.Size, MetricHistory: NotIncluded,
		}
		checkError := file.CheckRestorable(masterKeyID)
		switch {
		case errors.Is(checkError, backup.ErrNewer):
			listed.Problem = new(BackupProblemNewerVersion)
		case errors.Is(checkError, backup.ErrOtherKey):
			listed.Problem, listed.MasterKeyId = new(BackupProblemOtherMasterKey), &file.Manifest.MasterKeyID
		case checkError != nil:
			listed.Problem = new(BackupProblemIncomplete)
		}
		switch {
		case file.Manifest.HasHistory():
			listed.MetricHistory = Included
		case len(file.Manifest.Databases) == 0:
			listed.MetricHistory = Unknown
		}
		if lastBackupAt == nil && !file.IsIncomplete && file.Manifest.MasterKeyID == masterKeyID {
			lastBackupAt = &listed.CreatedAt
		}
		backups = append(backups, listed)
	}
	return backups, lastBackupAt
}

// newReplacedData returns the replaced data for the answer. restorableError is why it can't be restored
// here, or nil.
func newReplacedData(replacedData restore.ReplacedData, restorableError error) *ReplacedData {
	answer := &ReplacedData{
		ReplacedAt: replacedData.ReplacedAt.UTC(), HubVersion: replacedData.HubVersion, Size: replacedData.Size, IsLastWorking: replacedData.IsLastWorking,
	}
	_, isNewer := errors.AsType[*restore.NewerDataError](restorableError)
	switch {
	case isNewer:
		answer.Problem = new(ReplacedDataProblemNewerVersion)
	case errors.Is(restorableError, restore.ErrKeyNeeded):
		answer.Problem, answer.MasterKeyId = new(ReplacedDataProblemOtherMasterKey), unlessEmpty(replacedData.MasterKeyID)
	case errors.Is(restorableError, restore.ErrKeyFileMounted):
		answer.Problem, answer.MasterKeyId = new(ReplacedDataProblemMasterKeyFileMounted), unlessEmpty(replacedData.MasterKeyID)
	case restorableError != nil:
		answer.Problem, answer.Reason = new(ReplacedDataProblemOther), new(restorableError.Error())
	}
	return answer
}

func newBackupFailure(failure backupruns.Failure) *BackupFailure {
	answer := &BackupFailure{
		Kind: BackupRunKind(failure.Kind), StartedAt: failure.StartedAt.UTC(), FailedAt: failure.FailedAt.UTC(),
		RestoredName: unlessEmpty(failure.DataName), Reason: failure.Cause.Error(),
	}
	if spaceError, isWithoutSpace := errors.AsType[*restore.NoSpaceError](failure.Cause); isWithoutSpace {
		answer.MissingSpace = &MissingSpace{ReplacedDataSize: spaceError.ReplacedSize, IsReplacedDataLastWorking: spaceError.IsReplacedLastWorking}
		if spaceError.DeletionError != nil {
			answer.MissingSpace.DeletionProblem = new(spaceError.DeletionError.Error())
		}
	}
	return answer
}

// CreateBackup answers 202 once a backup has begun.
func (operations operations) CreateBackup(ctx context.Context, _ CreateBackupRequestObject) (CreateBackupResponseObject, error) {
	startError := operations.backups.StartBackup(ctx, requestCaller(ctx))
	switch {
	case errors.Is(startError, backupruns.ErrBusy):
		return CreateBackup409ApplicationProblemPlusJSONResponse{newConflictResponse(busyDetail)}, nil
	case errors.Is(startError, backup.ErrInUse), errors.Is(startError, backup.ErrUnusable):
		return CreateBackup409ApplicationProblemPlusJSONResponse{newConflictResponse(sentence(startError))}, nil
	case startError != nil:
		return nil, startError
	}
	return CreateBackup202Response{}, nil
}

// RestoreBackup answers 202 once a restore has begun. A wrong code is a 400 at its field.
func (operations operations) RestoreBackup(ctx context.Context, request RestoreBackupRequestObject) (RestoreBackupResponseObject, error) {
	dataName, code, problem := decodeRestore(*request.Body)
	if problem != nil {
		return RestoreBackup400ApplicationProblemPlusJSONResponse{ProblemApplicationProblemPlusJSONResponse(*problem)}, nil
	}
	session, _ := requestSession(ctx)
	startError := operations.backups.StartRestore(ctx, dataName, requestCaller(ctx), func() (codeStep int64, useError error) {
		return operations.accounts.UseCodeForRestore(ctx, session, code, dataName, sourceIP(ctx))
	})
	if waitError, isWait := errors.AsType[*accounts.WaitError](startError); isWait {
		return RestoreBackup429ApplicationProblemPlusJSONResponse{newWaitResponse(waitError, "")}, nil
	}
	if refusedError, isRefused := errors.AsType[*backupruns.RefusedError](startError); isRefused {
		return RestoreBackup409ApplicationProblemPlusJSONResponse(newProblem(http.StatusConflict, refusalDetail(refusedError))), nil
	}
	switch {
	case errors.Is(startError, backupruns.ErrBusy):
		return RestoreBackup409ApplicationProblemPlusJSONResponse(newProblem(http.StatusConflict, busyDetail)), nil
	case errors.Is(startError, backup.ErrInUse):
		return RestoreBackup409ApplicationProblemPlusJSONResponse(newProblem(http.StatusConflict, sentence(startError))), nil
	case errors.Is(startError, backupruns.ErrUnknownData):
		return RestoreBackup404ApplicationProblemPlusJSONResponse(newProblem(http.StatusNotFound, "The hub has no data with this name to restore.")), nil
	case errors.Is(startError, accounts.ErrWrongCode):
		return RestoreBackup400ApplicationProblemPlusJSONResponse{newWrongCodeResponse(code)}, nil
	case errors.Is(startError, accounts.ErrSecondFactorOff):
		return RestoreBackup409ApplicationProblemPlusJSONResponse(newSecondFactorOffProblem()), nil
	case errors.Is(startError, accounts.ErrNoSession): // since the check of the route
		return RestoreBackup401ApplicationProblemPlusJSONResponse{newNotSignedInResponse()}, nil
	case startError != nil:
		return nil, startError
	}
	return RestoreBackup202Response{}, nil
}

// refusalDetail returns why the data can't be restored here, and what the user can do instead.
func refusalDetail(refusedError *backupruns.RefusedError) string {
	detail := sentence(refusedError)
	_, isNewer := errors.AsType[*restore.NewerDataError](refusedError)
	switch {
	case isNewer:
		return detail + " The command elohim-hub restore can restore it, for that version to start with."
	case errors.Is(refusedError, backup.ErrOtherKey), errors.Is(refusedError, restore.ErrKeyNeeded):
		return detail + " The command elohim-hub restore can restore it: it asks for that key."
	case errors.Is(refusedError, restore.ErrKeyFileMounted):
		return detail + " Then restore it with the command elohim-hub restore."
	}
	return detail
}

// decodeRestore reads the body of a restore, as strictly as decodeRegistration does a registration.
// Which data it's for is only looked at later.
func decodeRestore(body json.RawMessage) (dataName string, code accounts.Code, problem *Problem) {
	texts, problem := decodeTexts(body, dataNameField, codeField)
	if problem != nil {
		return "", accounts.Code{}, problem
	}
	code, detail := accounts.ParseCode(accounts.CodeFromAuthenticator, texts[codeField])
	if detail != "" {
		fieldsProblem := newFieldsProblem([]FieldError{{Pointer: "/" + codeField, Detail: detail}})
		return "", accounts.Code{}, &fieldsProblem
	}
	return texts[dataNameField], code, nil
}

// DeleteReplacedData answers 204 once the data that the last restore replaced is deleted.
func (operations operations) DeleteReplacedData(ctx context.Context, _ DeleteReplacedDataRequestObject) (DeleteReplacedDataResponseObject, error) {
	deleteError := operations.backups.DeleteReplacedData(ctx, requestCaller(ctx))
	refusedError, isRefused := errors.AsType[*backupruns.RefusedError](deleteError)
	switch {
	case isRefused:
		return DeleteReplacedData409ApplicationProblemPlusJSONResponse(newProblem(http.StatusConflict, sentence(refusedError))), nil
	case errors.Is(deleteError, backupruns.ErrBusy):
		return DeleteReplacedData409ApplicationProblemPlusJSONResponse(newProblem(http.StatusConflict, busyDetail)), nil
	case errors.Is(deleteError, restore.ErrNoReplacedData):
		return DeleteReplacedData404ApplicationProblemPlusJSONResponse{ProblemApplicationProblemPlusJSONResponse(newProblem(http.StatusNotFound, "There is no replaced data."))}, nil
	case deleteError != nil:
		return nil, deleteError
	}
	return DeleteReplacedData204Response{}, nil
}

// newRestoredTime returns what everybody may know of the hub's last restore, also without a session.
func newRestoredTime(notice backupruns.RestoreNotice) RestoredTime {
	return RestoredTime{DataFrom: notice.DataFrom, IsReplacedData: notice.IsReplacedData}
}

// GetRestoreNotice answers with the notice about the hub's last restore, or without one.
func (operations operations) GetRestoreNotice(ctx context.Context, _ GetRestoreNoticeRequestObject) (GetRestoreNoticeResponseObject, error) {
	notice, readError := operations.backups.RestoreNotice(ctx)
	if readError != nil {
		return nil, readError
	}
	var answer GetRestoreNotice200JSONResponse
	if notice != nil {
		answer.Current = &RestoreNotice{Id: notice.RestoreID, Restored: newRestoredTime(*notice)}
	}
	return answer, nil
}

// DismissRestoreNotice answers 204 once the notice is dismissed for everybody, by whomever.
func (operations operations) DismissRestoreNotice(ctx context.Context, request DismissRestoreNoticeRequestObject) (DismissRestoreNoticeResponseObject, error) {
	dismissError := operations.backups.DismissRestoreNotice(ctx, request.Id, requestCaller(ctx))
	if errors.Is(dismissError, backupruns.ErrUnknownNotice) {
		return DismissRestoreNotice404ApplicationProblemPlusJSONResponse{
			ProblemApplicationProblemPlusJSONResponse(newProblem(http.StatusNotFound, "The hub's last restore is another one.")),
		}, nil
	}
	if dismissError != nil {
		return nil, dismissError
	}
	return DismissRestoreNotice204Response{}, nil
}

func newConflictResponse(detail string) ProblemApplicationProblemPlusJSONResponse {
	return ProblemApplicationProblemPlusJSONResponse(newProblem(http.StatusConflict, detail))
}

// sentence returns the text of an error of the packages for backups as a sentence. They name no path of
// the folder of the backups, and nothing that a client sent.
func sentence(cause error) string {
	text := cause.Error()
	return fmt.Sprintf("%s%s.", strings.ToUpper(text[:1]), text[1:])
}
