package restore

import (
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// disk is a model of what a power loss leaves of a hub's files. It follows the file operations
// on the folder root, and knows which of them the disk is certain to have: a name is only there
// for certain once its folder was synced, and content once its file was.
type disk struct {
	root string
	// initial is what the disk had at first.
	initial tree
	steps   []diskStep
}

// diskStep is a file operation that was done.
type diskStep struct {
	fileOperation
	// content is only set for a syncFileOperation.
	content string
	// unsyncedFolders are those that have to be synced before the disk has it for certain.
	unsyncedFolders map[string]struct{}
}

func newDisk(test *testing.T, initial tree) *disk {
	test.Helper()
	return &disk{root: initial.write(test), initial: initial}
}

// addBackup adds the databases of a backup in folder, as Folder.Read leaves them: they were
// synced themselves, but no folder was.
func (disk *disk) addBackup(test *testing.T, folder, owner string) {
	test.Helper()
	files := backupFiles(folder, owner)
	for _, addedPath := range slices.Sorted(maps.Keys(files)) { // the folder comes first
		fullPath, step := filepath.Join(disk.root, addedPath), diskStep{unsyncedFolders: map[string]struct{}{path.Dir(path.Clean(addedPath)): {}}}
		step.path = path.Clean(addedPath)
		if addedPath == folder {
			step.kind = createFolderOperation
			if createError := os.Mkdir(fullPath, 0o700); createError != nil {
				test.Fatal(createError)
			}
			disk.steps = append(disk.steps, step)
			continue
		}
		step.kind = createFileOperation
		if writeError := os.WriteFile(fullPath, []byte(owner), 0o600); writeError != nil {
			test.Fatal(writeError)
		}
		disk.steps = append(disk.steps, step, diskStep{fileOperation: fileOperation{kind: syncFileOperation, path: step.path}, content: owner})
	}
}

// relativePath returns a path in the disk's root as the trees have it, without the slash at the
// end of a folder's.
func (disk *disk) relativePath(test *testing.T, fullPath string) string {
	test.Helper()
	relative, relativeError := filepath.Rel(disk.root, fullPath)
	if relativeError != nil {
		test.Fatal(relativeError)
	}
	return relative
}

// follow takes note of an operation that was done.
func (disk *disk) follow(test *testing.T, operation fileOperation) {
	test.Helper()
	step := diskStep{fileOperation: operation, unsyncedFolders: map[string]struct{}{}}
	step.path = disk.relativePath(test, operation.path)
	switch operation.kind {
	case syncFolderOperation:
		for _, earlierStep := range disk.steps {
			delete(earlierStep.unsyncedFolders, step.path)
		}
		return
	case syncFileOperation:
		content, readError := os.ReadFile(operation.path)
		if readError != nil {
			test.Fatal(readError)
		}
		step.content = string(content)
	case writeFileOperation, closeFileOperation:
		return
	case renameOperation:
		step.newPath = disk.relativePath(test, operation.newPath)
		step.unsyncedFolders[path.Dir(step.newPath)] = struct{}{}
		fallthrough
	default:
		step.unsyncedFolders[path.Dir(step.path)] = struct{}{}
	}
	if operation.kind == removeOperation {
		disk.forgetFolder(step.path)
	}
	disk.steps = append(disk.steps, step)
}

// forgetFolder is for the removal of what is at removedPath. If that is a folder, whatever was done
// in it is certain once the removal is.
func (disk *disk) forgetFolder(removedPath string) {
	for _, earlierStep := range disk.steps {
		if _, isUnsynced := earlierStep.unsyncedFolders[removedPath]; isUnsynced {
			delete(earlierStep.unsyncedFolders, removedPath)
			earlierStep.unsyncedFolders[path.Dir(removedPath)] = struct{}{}
		}
	}
}

// copyOf returns a copy of the disk in a folder of its own, whose files are as they are now: what
// Linux has in memory stays when only the process ends.
func copyOf(test *testing.T, original *disk) *disk {
	test.Helper()
	copied := &disk{root: readTree(test, original.root).write(test), initial: original.initial, steps: slices.Clone(original.steps)}
	for stepIndex, step := range original.steps {
		unsyncedFolders := make(map[string]struct{}, len(step.unsyncedFolders))
		for folder := range step.unsyncedFolders {
			unsyncedFolders[folder] = struct{}{}
		}
		copied.steps[stepIndex].unsyncedFolders = unsyncedFolders
	}
	return copied
}

// afterPowerLoss returns the trees that a power loss at this moment can leave. Of the steps that
// the disk isn't certain to have, it has all, none, all but one, or only one.
func (disk *disk) afterPowerLoss() []tree {
	var uncertainSteps []int
	for stepIndex, step := range disk.steps {
		if len(step.unsyncedFolders) > 0 {
			uncertainSteps = append(uncertainSteps, stepIndex)
		}
	}
	trees := make([]tree, 0, 2+2*len(uncertainSteps))
	trees = append(trees, disk.with(func(int) bool { return true }), disk.with(func(int) bool { return false }))
	for _, uncertainStep := range uncertainSteps {
		trees = append(trees,
			disk.with(func(stepIndex int) bool { return stepIndex != uncertainStep }),
			disk.with(func(stepIndex int) bool { return stepIndex == uncertainStep }))
	}
	return trees
}

// with returns the tree with the steps that the disk has for certain and, of the others, those
// that isStored says.
func (disk *disk) with(isStored func(stepIndex int) bool) tree {
	root := newStoredFolder()
	for _, storedPath := range slices.Sorted(maps.Keys(disk.initial)) { // each folder comes before what is in it
		stored := &storedFile{content: disk.initial[storedPath]}
		if strings.HasSuffix(storedPath, "/") {
			stored = newStoredFolder()
		}
		root.folderOf(storedPath).inside[path.Base(storedPath)] = stored
	}
	for stepIndex, step := range disk.steps {
		if len(step.unsyncedFolders) == 0 || isStored(stepIndex) {
			step.repeat(root)
		}
	}
	left := tree{}
	root.addTo(left, "")
	return left
}

// storedFile is a file or a folder on a disk. It's a model in memory: a test makes some hundred
// thousand of them, and go test notes each real file that a test opens.
type storedFile struct {
	content string
	// inside is what is in a folder by its name, or nil for a file.
	inside map[string]*storedFile
}

func newStoredFolder() *storedFile {
	return &storedFile{inside: map[string]*storedFile{}}
}

// folderOf returns the folder in this one that the file or folder at filePath belongs into, or one
// that is nowhere if that is missing.
func (storedFile *storedFile) folderOf(filePath string) (folder *storedFile) {
	folder = storedFile
	for name := range strings.SplitSeq(path.Dir(path.Clean(filePath)), "/") {
		if name == "." {
			continue
		}
		next, isThere := folder.inside[name]
		if !isThere {
			return newStoredFolder()
		}
		folder = next
	}
	return folder
}

// addTo adds what is in this folder to the tree. prefix is its path with a slash at the end.
func (storedFile *storedFile) addTo(left tree, prefix string) {
	for name, inner := range storedFile.inside {
		if inner.inside == nil {
			left[prefix+name] = inner.content
			continue
		}
		folder := fmt.Sprintf("%s%s/", prefix, name)
		left[folder] = ""
		inner.addTo(left, folder)
	}
}

// repeat does the step in the folder root. A step that relies on one that is missing there does
// nothing.
func (step diskStep) repeat(root *storedFile) {
	folder, name := root.folderOf(step.path), path.Base(step.path)
	stored, isThere := folder.inside[name]
	switch step.kind {
	case createFolderOperation:
		folder.inside[name] = newStoredFolder()
	case createFileOperation:
		folder.inside[name] = &storedFile{}
	case syncFileOperation:
		if isThere {
			stored.content = step.content
		}
	case renameOperation:
		newFolder, newName := root.folderOf(step.newPath), path.Base(step.newPath)
		// Linux doesn't replace a folder that has something in it.
		if replaced, isTaken := newFolder.inside[newName]; isThere && (!isTaken || len(replaced.inside) == 0) {
			delete(folder.inside, name)
			newFolder.inside[newName] = stored
		}
	case removeOperation:
		if isThere && len(stored.inside) == 0 {
			delete(folder.inside, name)
		}
	case removeAllOperation:
		delete(folder.inside, name)
	}
}

// interruption is what happens to the process before one of its file operations, or in the middle
// of one that has several steps. The index counts all of these moments, from 0.
type interruption func(operationIndex int) error

// noInterruption lets the work end.
func noInterruption(int) error { return nil }

// killedAt ends the process at the moment with this index, as a kill does.
func killedAt(killedIndex int) interruption {
	return func(operationIndex int) error {
		if operationIndex == killedIndex {
			runtime.Goexit()
		}
		return nil
	}
}

// failingFrom has the operation at the moment with this index fail, and all after it too, or only
// this one.
func failingFrom(failingIndex int, failsForGood bool, failure error) interruption {
	return func(operationIndex int) error {
		if operationIndex == failingIndex || failsForGood && operationIndex > failingIndex {
			return failure
		}
		return nil
	}
}

// workOn opens the hub's data on the disk and calls work, until interrupt ends or fails it. It
// returns the number of moments at which it could have, and whether work came to its end.
func (disk *disk) workOn(test *testing.T, isKeyWithData bool, interrupt interruption, work func(data *HubData)) (operationCount int, isEnded bool) {
	test.Helper()
	data := openTestData(test, disk.root, isKeyWithData)
	// As the end of a process does.
	defer closeTestData(test, data)
	interruptNow := func() error {
		operationIndex := operationCount
		operationCount++
		return interrupt(operationIndex)
	}
	data.files.carryOut = func(operation fileOperation, change func() error) error {
		if failure := interruptNow(); failure != nil {
			return failure
		}
		switch operation.kind {
		case writeKeyFileOperation:
			writeError := disk.writeInSteps(test, operation.path, []string{"", "elohim-master-key-v1:"}, interruptNow, change)
			if writeError == nil {
				disk.follow(test, fileOperation{kind: syncFileOperation, path: operation.path})
			}
			return writeError
		case copyDatabaseOperation:
			return disk.writeInSteps(test, operation.path, []string{"", "SQLite format"}, interruptNow, change)
		}
		if changeError := change(); changeError != nil {
			return changeError
		}
		disk.follow(test, operation)
		return nil
	}
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		work(data)
		isEnded = true
	}()
	<-ended
	return operationCount, isEnded
}

// writeInSteps has write create the file at path, or none if it fails. Before that, it calls
// interruptNow with a file there that has each of partialContents, which an interruption of write can
// leave.
func (disk *disk) writeInSteps(test *testing.T, path string, partialContents []string, interruptNow, write func() error) error {
	test.Helper()
	disk.follow(test, fileOperation{kind: createFileOperation, path: path})
	for _, partialContent := range partialContents {
		if createError := os.WriteFile(path, []byte(partialContent), 0o400); createError != nil {
			test.Error(createError)
			return createError
		}
		if failure := interruptNow(); failure != nil {
			return failure
		}
		if removeError := os.Remove(path); removeError != nil {
			test.Error(removeError)
			return removeError
		}
	}
	writeError := write()
	if writeError != nil {
		disk.follow(test, fileOperation{kind: removeOperation, path: path})
	}
	return writeError
}
