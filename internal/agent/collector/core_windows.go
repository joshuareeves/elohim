package collector

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Windows' control codes for disks, from winioctl.h. None of them asks for
// read or write access to the disk (FILE_ANY_ACCESS in the code's access bits,
// https://learn.microsoft.com/en-us/windows-hardware/drivers/kernel/defining-i-o-control-codes).
const (
	diskPerformanceCode      = 0x070020 // IOCTL_DISK_PERFORMANCE
	storageDeviceNumberCode  = 0x2D1080 // IOCTL_STORAGE_GET_DEVICE_NUMBER
	storageQueryPropertyCode = 0x2D1400 // IOCTL_STORAGE_QUERY_PROPERTY
)

// diskInterfaceClass is GUID_DEVINTERFACE_DISK
// (https://learn.microsoft.com/en-us/windows-hardware/drivers/install/guid-devinterface-disk).
var diskInterfaceClass = windows.GUID{
	Data1: 0x53F56307, Data2: 0xB6BF, Data3: 0x11D0, Data4: [8]byte{0x94, 0xF2, 0x00, 0xA0, 0xC9, 0x1E, 0xFB, 0x8B},
}

// Calls that golang.org/x/sys/windows doesn't have.
var (
	kernelLibrary                   = windows.NewLazySystemDLL("kernel32.dll")
	globalMemoryStatusProcedure     = kernelLibrary.NewProc("GlobalMemoryStatusEx")
	enumeratePageFilesProcedure     = kernelLibrary.NewProc("K32EnumPageFilesW")
	querySystemInformationProcedure = windows.NewLazySystemDLL("ntdll.dll").NewProc("NtQuerySystemInformationEx")
)

var (
	errNoProcessors = errors.New("no active processors were reported")
	errShortAnswer  = errors.New("the answer is shorter than documented")
	errLongAnswer   = errors.New("the answer is longer than the space for it")
)

// processorPerformance is SYSTEM_PROCESSOR_PERFORMANCE_INFORMATION, with times
// in units of 100 ns. Microsoft documents its size and first three members
// (https://learn.microsoft.com/en-us/windows/win32/api/winternl/nf-winternl-ntquerysysteminformation)
// and calls the rest reserved; their meaning is from
// https://www.geoffchappell.com/studies/windows/km/ntoskrnl/api/ex/sysinfo/processor_performance.htm.
type processorPerformance struct {
	idleTime, kernelTime, userTime  uint64
	deferredCallTime, interruptTime uint64
	_                               uint32 // the number of interrupts
}

// memoryStatusBuffer is MEMORYSTATUSEX
// (https://learn.microsoft.com/en-us/windows/win32/api/sysinfoapi/ns-sysinfoapi-memorystatusex).
type memoryStatusBuffer struct {
	length                           uint32
	_                                uint32 // the share in use, in percent
	totalPhysical, availablePhysical uint64
	_, _                             uint64 // what can be committed, not the page file
	_, _, _                          uint64 // virtual memory
}

// pageFileInformation is ENUM_PAGE_FILE_INFORMATION, in pages
// (https://learn.microsoft.com/en-us/windows/win32/api/psapi/ns-psapi-enum_page_file_information).
type pageFileInformation struct {
	_, _                  uint32 // the structure's size, and a reserved member
	totalSize, totalInUse uintptr
	_                     uintptr // the highest use
}

// storageDeviceNumber is STORAGE_DEVICE_NUMBER
// (https://learn.microsoft.com/en-us/windows/win32/api/winioctl/ns-winioctl-storage_device_number).
type storageDeviceNumber struct {
	_            uint32 // the type of device
	deviceNumber uint32
	_            uint32 // the partition's number
}

// storageDeviceDescriptor is the beginning of STORAGE_DEVICE_DESCRIPTOR
// (https://learn.microsoft.com/en-us/windows/win32/api/winioctl/ns-winioctl-storage_device_descriptor).
// What comes after the bus type isn't used.
type storageDeviceDescriptor struct {
	_, _    uint32    // the version and size
	_       [4]byte   // the SCSI type, and two properties
	_       [4]uint32 // where the maker's, product's and other texts begin
	busType uint32
}

// storageDeviceAnswer has room for a whole STORAGE_DEVICE_DESCRIPTOR with the
// texts and data of the bus that follow it. Microsoft doesn't say what a
// driver returns where there is room for more than its first two members but
// not for all of it.
type storageDeviceAnswer struct {
	descriptor storageDeviceDescriptor
	_          [992]byte
}

// diskPerformance is DISK_PERFORMANCE
// (https://learn.microsoft.com/en-us/windows-hardware/drivers/ddi/ntdddisk/ns-ntdddisk-_disk_performance).
// The byte counts have 64 bits. They stop while counting is turned off, but
// aren't reset by it.
type diskPerformance struct {
	bytesRead, bytesWritten uint64
	_                       [3]uint64 // times
	_                       [4]uint32 // numbers of requests
	_                       uint64    // when this was read
	_                       uint32    // the storage manager's own number for the disk
	_                       [8]uint16 // its name
}

// The sizes and offsets of the structures above in 64-bit Windows, from their
// documented definitions. A wrong one doesn't compile.
var (
	_ [48]byte   = [unsafe.Sizeof(processorPerformance{})]byte{}
	_ [64]byte   = [unsafe.Sizeof(memoryStatusBuffer{})]byte{}
	_ [32]byte   = [unsafe.Sizeof(pageFileInformation{})]byte{}
	_ [12]byte   = [unsafe.Sizeof(storageDeviceNumber{})]byte{}
	_ [28]byte   = [unsafe.Offsetof(storageDeviceDescriptor{}.busType)]byte{}
	_ [1024]byte = [unsafe.Sizeof(storageDeviceAnswer{})]byte{}
	_ [88]byte   = [unsafe.Sizeof(diskPerformance{})]byte{}
)

// systemCalls makes the calls of windowsCalls. None of them is documented to
// need administrator rights as it is used here.
type systemCalls struct{}

// newCoreReader returns the reader of this machine's core series. Windows has
// no host root: the agent runs on the machine itself, not in a container.
func newCoreReader(_ string, logger *slog.Logger) *windowsReader {
	return newWindowsReader(systemCalls{}, logger)
}

// processorTimes asks each processor group for its processors with
// NtQuerySystemInformationEx. Microsoft documents only the function without
// Ex, which answers for the calling thread's group: at most 64 processors. The
// group as input, and that no more processors are returned than fit, are from
// https://www.geoffchappell.com/studies/windows/km/ntoskrnl/api/ex/sysinfo/queryex.htm.
func (systemCalls) processorTimes() ([]processorTimes, error) {
	// Microsoft may remove such functions, and Call would panic.
	if findError := querySystemInformationProcedure.Find(); findError != nil {
		return nil, findError
	}
	var processors []processorTimes
	// Groups are numbered from 0, and one that doesn't exist has no processors
	// (https://learn.microsoft.com/en-us/windows/win32/procthread/processor-groups).
	for group := uint16(0); ; group++ {
		activeCount := windows.GetActiveProcessorCount(group)
		if activeCount == 0 {
			break
		}
		answer := make([]processorPerformance, activeCount)
		var answerBytes uint32
		//nolint:gosec // G103: the call takes addresses; each goes with the size of what is there, and Call keeps it alive.
		statusRegister, _, _ := querySystemInformationProcedure.Call(
			windows.SystemProcessorPerformanceInformation,
			uintptr(unsafe.Pointer(&group)), unsafe.Sizeof(group),
			uintptr(unsafe.Pointer(&answer[0])), uintptr(activeCount)*unsafe.Sizeof(answer[0]),
			uintptr(unsafe.Pointer(&answerBytes)))
		// The error that Call returns is the thread's last one, which this
		// function doesn't set: it reports failure only by its status, in the
		// lower half of what it returns.
		queryStatus := windows.NTStatus(statusRegister & 0xFFFFFFFF)
		if queryStatus != windows.STATUS_SUCCESS {
			return nil, fmt.Errorf("asking processor group %d: %w", group, queryStatus)
		}
		answerCount := uintptr(answerBytes) / unsafe.Sizeof(answer[0])
		if answerCount > uintptr(len(answer)) {
			return nil, fmt.Errorf("asking processor group %d: %w", group, errLongAnswer)
		}
		for _, performance := range answer[:answerCount] {
			processors = append(processors, processorTimes{
				user: performance.userTime, kernel: performance.kernelTime, idle: performance.idleTime,
				interrupt: performance.interruptTime, deferredCall: performance.deferredCallTime,
			})
		}
	}
	if len(processors) == 0 {
		return nil, errNoProcessors
	}
	return processors, nil
}

func (systemCalls) timeSinceBoot() time.Duration {
	return windows.DurationSinceBoot()
}

func (systemCalls) memory() (memoryStatus, error) {
	var status memoryStatusBuffer
	status.length = uint32(unsafe.Sizeof(status))
	//nolint:gosec // G103: the call takes an address; the structure holds its own size, and Call keeps it alive.
	if succeeded, _, callError := globalMemoryStatusProcedure.Call(uintptr(unsafe.Pointer(&status))); succeeded == 0 {
		return memoryStatus{}, callError
	}
	return memoryStatus{totalBytes: status.totalPhysical, availableBytes: status.availablePhysical}, nil
}

// addPageFile is called by K32EnumPageFilesW with each page file, and adds it
// to totals, in pages. It is made once, because callbacks are never freed.
var addPageFile = windows.NewCallback(func(totals *pageFileInformation, pageFile *pageFileInformation, _ uintptr) uintptr {
	totals.totalSize += pageFile.totalSize
	totals.totalInUse += pageFile.totalInUse
	return 1 // go on with the next
})

func (systemCalls) pageFiles() (pageFileTotals, error) {
	var totals pageFileInformation
	// What this answers on a machine without a page file isn't documented. If
	// it fails there, the swap series are missing instead of 0.
	//nolint:gosec // G103: the call passes the address on to addPageFile; Call keeps what is there alive.
	if succeeded, _, callError := enumeratePageFilesProcedure.Call(addPageFile, uintptr(unsafe.Pointer(&totals))); succeeded == 0 {
		return pageFileTotals{}, callError
	}
	pageBytes := uintptr(os.Getpagesize())
	return pageFileTotals{totalBytes: uint64(totals.totalSize * pageBytes), usedBytes: uint64(totals.totalInUse * pageBytes)}, nil
}

func (systemCalls) driveLetters() (uint32, error) {
	return windows.GetLogicalDrives()
}

func (systemCalls) isFixedDrive(root string) bool {
	rootText, encodeError := windows.UTF16PtrFromString(root)
	return encodeError == nil && windows.GetDriveType(rootText) == windows.DRIVE_FIXED
}

// driveSpace returns the size and free space that count for the agent's user:
// with a quota both are lower than the volume's
// (https://learn.microsoft.com/en-us/windows/win32/api/fileapi/nf-fileapi-getdiskfreespaceexw).
func (systemCalls) driveSpace(root string) (volumeSpace, error) {
	rootText, encodeError := windows.UTF16PtrFromString(root)
	if encodeError != nil {
		return volumeSpace{}, encodeError
	}
	var space volumeSpace
	measureError := windows.GetDiskFreeSpaceEx(rootText, &space.availableBytes, &space.totalBytes, nil)
	return space, measureError
}

func (systemCalls) diskPaths() ([]string, error) {
	// An empty device name stands for every device.
	paths, listError := windows.CM_Get_Device_Interface_List("", &diskInterfaceClass, windows.CM_GET_DEVICE_INTERFACE_LIST_PRESENT)
	if errors.Is(listError, windows.ERROR_NO_SUCH_DEVICE_INTERFACE) {
		return nil, nil // a machine without disks
	}
	return paths, listError
}

func (systemCalls) identifyDisk(path string) (diskIdentity, error) {
	disk, openError := openDisk(path)
	if openError != nil {
		return diskIdentity{}, openError
	}
	// Nothing was written, so a failed close loses nothing.
	defer func() { _ = windows.CloseHandle(disk) }()
	numbered, numberError := askDisk[storageDeviceNumber](disk, storageDeviceNumberCode, nil, unsafe.Sizeof(storageDeviceNumber{}))
	if numberError != nil {
		return diskIdentity{}, fmt.Errorf("asking for its number: %w", numberError)
	}
	// A STORAGE_PROPERTY_QUERY: StorageDeviceProperty, PropertyStandardQuery and
	// no parameters are all 0
	// (https://learn.microsoft.com/en-us/windows/win32/api/winioctl/ns-winioctl-storage_property_query).
	device, propertyError := askDisk[storageDeviceAnswer](
		disk, storageQueryPropertyCode, make([]byte, 12), unsafe.Sizeof(storageDeviceDescriptor{}))
	if propertyError != nil {
		return diskIdentity{}, fmt.Errorf("asking for its bus: %w", propertyError)
	}
	return diskIdentity{number: numbered.deviceNumber, busType: device.descriptor.busType}, nil
}

// diskTransfer reads a disk's counters. Asking for them also makes Windows
// count, where that is turned off
// (https://learn.microsoft.com/en-us/windows/win32/api/winioctl/ni-winioctl-ioctl_disk_performance).
// It isn't turned off again: others may have come to rely on it since.
func (systemCalls) diskTransfer(path string) (transferredBytes, error) {
	disk, openError := openDisk(path)
	if openError != nil {
		return transferredBytes{}, openError
	}
	// Nothing was written, so a failed close loses nothing.
	defer func() { _ = windows.CloseHandle(disk) }()
	performance, askError := askDisk[diskPerformance](disk, diskPerformanceCode, nil, unsafe.Sizeof(diskPerformance{}))
	return transferredBytes{inbound: performance.bytesRead, outbound: performance.bytesWritten}, askError
}

// openDisk opens a disk with no access to its data, which is enough for its
// statistics and needs no administrator
// (https://learn.microsoft.com/en-us/windows/win32/api/fileapi/nf-fileapi-createfilew).
func openDisk(path string) (windows.Handle, error) {
	pathText, encodeError := windows.UTF16PtrFromString(path)
	if encodeError != nil {
		return windows.InvalidHandle, encodeError
	}
	const noAccess = 0
	const shareAll = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE
	return windows.CreateFile(pathText, noAccess, shareAll, nil, windows.OPEN_EXISTING, 0, 0)
}

// askDisk sends a control code with question to an open disk and returns the
// answer, of which at least the first requiredBytes must have come back.
func askDisk[TAnswer any](disk windows.Handle, controlCode uint32, question []byte, requiredBytes uintptr) (TAnswer, error) {
	var answer, noAnswer TAnswer
	//nolint:gosec // G115: the answers are structures of at most 1 KiB.
	answerBytes := uint32(unsafe.Sizeof(answer))
	var returnedBytes uint32
	//nolint:gosec // G103: the call takes addresses; each goes with the size of what is there. G115: a question is at most 12 bytes.
	askError := windows.DeviceIoControl(
		disk, controlCode, unsafe.SliceData(question), uint32(len(question)),
		(*byte)(unsafe.Pointer(&answer)), answerBytes, &returnedBytes, nil)
	if askError != nil {
		return noAnswer, askError
	}
	if uintptr(returnedBytes) < requiredBytes {
		return noAnswer, errShortAnswer
	}
	return answer, nil
}

// networkAdapters returns every row of the table of interfaces, with 64-bit
// counters of bytes
// (https://learn.microsoft.com/en-us/windows/win32/api/netioapi/nf-netioapi-getiftable2ex).
func (systemCalls) networkAdapters() ([]networkAdapter, error) {
	var table *windows.MibIfTable2
	if listError := windows.GetIfTable2Ex(windows.MibIfTableNormal, &table); listError != nil {
		return nil, listError
	}
	//nolint:gosec // G103: the function takes a pointer of any type, here to the table Windows allocated.
	defer windows.FreeMibTable(unsafe.Pointer(table))
	//nolint:gosec // G103: the table is declared with one row and has NumEntries.
	rows := unsafe.Slice(&table.Table[0], table.NumEntries)
	adapters := make([]networkAdapter, 0, len(rows))
	for rowIndex := range rows {
		row := &rows[rowIndex]
		adapters = append(adapters, networkAdapter{
			identifier: row.InterfaceLuid,
			// A copy, since the table is freed.
			alias:             slices.Clone(row.Alias[:]),
			flags:             row.InterfaceAndOperStatusFlags,
			operationalStatus: row.OperStatus,
			received:          row.InOctets,
			sent:              row.OutOctets,
		})
	}
	return adapters, nil
}
