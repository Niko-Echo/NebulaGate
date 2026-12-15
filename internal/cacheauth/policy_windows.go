//go:build windows && amd64

package cacheauth

import (
	"path/filepath"
	"runtime"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// These process exit codes are the only result payload. A client must obtain
// the code from a trusted, specific invocation, never from LastTaskResult.
type result = Result

const (
	completed  = Completed
	partial    = Partial
	failed     = Failed
	guardBusy  = GuardBusy
	timedOut   = TimedOut
	unverified = Unverified
)

const (
	systemMemoryListInformation = 80
	systemFileCacheInformation  = 81
)

type fileCacheInfo struct {
	current, peak               uintptr
	faults                      uint32
	minimum, maximum            uintptr
	transition, peakTransition  uintptr
	transitionRepurposed, flags uint32
}

// The caller holds the bootstrap mutex and supplies the verified protected
// guard when one exists. No path or per-region option crosses this API.
func executeWithinPermit(guard syscall.Handle, now func() time.Time, deadline time.Time, connected func() bool,
	enablePrivileges func() (func(), bool), setInformation func(class uintptr, payload unsafe.Pointer, size uintptr) int32) result {
	if !now().Before(deadline) || !connected() {
		return timedOut
	}
	// On a clean host there is no protected file yet. The caller still
	// holds the same bootstrap mutex as every model and task invocation.
	if guard != 0 {
		overlapped, status := lockGuard(guard, true)
		if status != completed {
			return status
		}
		defer unlockGuard(guard, &overlapped)
	}
	restore, ok := enablePrivileges()
	if !ok {
		return failed
	}
	defer restore()

	workingSets, lowStandby := uint32(2), uint32(5)
	cache := fileCacheInfo{minimum: ^uintptr(0), maximum: ^uintptr(0)}
	policy := [...]struct {
		class uintptr
		data  unsafe.Pointer
		size  uintptr
	}{
		{systemMemoryListInformation, unsafe.Pointer(&workingSets), unsafe.Sizeof(workingSets)},
		{systemFileCacheInformation, unsafe.Pointer(&cache), unsafe.Sizeof(cache)},
		{systemMemoryListInformation, unsafe.Pointer(&lowStandby), unsafe.Sizeof(lowStandby)},
	}
	successes := 0
	for _, step := range policy {
		if !now().Before(deadline) || !connected() {
			return timedOut
		}
		if setInformation(step.class, step.data, step.size) >= 0 {
			successes++
		}
	}
	if !now().Before(deadline) || !connected() {
		return timedOut
	}
	switch successes {
	case len(policy):
		return completed
	case 0:
		return failed
	default:
		return partial
	}
}

// The supervisor owns both lifetime locks. Require a validated busy mutex
// and an existing shared byte lock, then overlap it with our own read lease.
// No handle belonging to the supervisor is opened, released or transferred.
func withResident(name string, guard windows.Handle, run func() Result) Result {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	release, status := lockBootstrap(name)
	if release != nil {
		release()
	}
	if status != GuardBusy || guard == 0 {
		return Unverified
	}
	h := syscall.Handle(guard)
	probe, status := lockGuard(h, true)
	if status == Completed {
		unlockGuard(h, &probe)
		return Unverified
	}
	if status != GuardBusy {
		return Unverified
	}
	lease, status := lockGuard(h, false)
	if status != Completed {
		return status
	}
	defer unlockGuard(h, &lease)
	return run()
}

func standbyWithinPermit(deadline time.Time, connected func() bool, enable func() (func(), bool),
	set func(uintptr, unsafe.Pointer, uintptr) int32) Result {
	valid := func() bool { return time.Now().Before(deadline) && connected() }
	if !valid() {
		return TimedOut
	}
	restore, ok := enable()
	if !ok {
		return Failed
	}
	defer restore()
	if !valid() {
		return TimedOut
	}
	lowStandby := uint32(5) // MemoryPurgeLowPriorityStandbyList only
	status := set(systemMemoryListInformation, unsafe.Pointer(&lowStandby), unsafe.Sizeof(lowStandby))
	if !valid() {
		return TimedOut
	}
	if status != 0 {
		return Failed
	}
	return Completed
}

func systemCleanup(guard windows.Handle, deadline time.Time, connected func() bool) result {
	return systemPolicy(guard, deadline, connected, false)
}

// Only the fixed system DLL exports implement the policy.
func systemPolicy(guard windows.Handle, deadline time.Time, connected func() bool, standby bool) result {
	var buffer [260]uint16
	count, _, _ := kernel.NewProc("GetSystemDirectoryW").Call(uintptr(unsafe.Pointer(&buffer[0])), uintptr(len(buffer)))
	if count == 0 || count >= uintptr(len(buffer)) {
		return unverified
	}
	systemDirectory := syscall.UTF16ToString(buffer[:count])
	nt := syscall.NewLazyDLL(filepath.Join(systemDirectory, "ntdll.dll")).NewProc("NtSetSystemInformation")
	advapi := syscall.NewLazyDLL(filepath.Join(systemDirectory, "advapi32.dll"))
	lookup := advapi.NewProc("LookupPrivilegeValueW")
	adjust := advapi.NewProc("AdjustTokenPrivileges")
	if nt.Find() != nil || lookup.Find() != nil || adjust.Find() != nil {
		return unverified
	}
	if policyDeadline := time.Now().Add(5 * time.Second); policyDeadline.Before(deadline) {
		deadline = policyDeadline
	}
	set := func(class uintptr, data unsafe.Pointer, size uintptr) int32 {
		status, _, _ := nt.Call(class, uintptr(data), size)
		return int32(status)
	}
	if standby {
		return standbyWithinPermit(deadline, connected, func() (func(), bool) {
			return enableCleanupPrivileges(lookup, adjust, true)
		}, set)
	}
	return executeWithinPermit(syscall.Handle(guard), time.Now, deadline, connected, func() (func(), bool) {
		return enableCleanupPrivileges(lookup, adjust, false)
	}, set)
}

type tokenPrivileges struct {
	count, luidLow, luidHigh, attributes uint32
}

func enableCleanupPrivileges(lookup, adjust *syscall.LazyProc, standby bool) (func(), bool) {
	process, err := syscall.GetCurrentProcess()
	if err != nil {
		return nil, false
	}
	var token syscall.Token
	if syscall.OpenProcessToken(process, syscall.TOKEN_ADJUST_PRIVILEGES|syscall.TOKEN_QUERY, &token) != nil {
		return nil, false
	}
	var previous [2]tokenPrivileges
	restore := func() {
		for index := len(previous) - 1; index >= 0; index-- {
			if previous[index].count != 0 {
				adjust.Call(uintptr(token), 0, uintptr(unsafe.Pointer(&previous[index])), 0, 0, 0)
			}
		}
		token.Close()
	}
	for index, privilege := range [...]string{"SeProfileSingleProcessPrivilege", "SeIncreaseQuotaPrivilege"} {
		if standby && index > 0 {
			break
		}
		name, _ := syscall.UTF16PtrFromString(privilege)
		request := tokenPrivileges{count: 1, attributes: 2} // SE_PRIVILEGE_ENABLED
		if ok, _, _ := lookup.Call(0, uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(&request.luidLow))); ok == 0 {
			restore()
			return nil, false
		}
		var size uint32
		ok, _, lastError := adjust.Call(uintptr(token), 0, uintptr(unsafe.Pointer(&request)),
			unsafe.Sizeof(previous[index]), uintptr(unsafe.Pointer(&previous[index])), uintptr(unsafe.Pointer(&size)))
		if ok == 0 || lastError != syscall.Errno(0) {
			restore()
			return nil, false
		}
	}
	return restore, true
}

// kernel32 is a Windows KnownDLL. No search for an application-provided DLL
// or executable is required to acquire the guard.
var kernel = syscall.NewLazyDLL("kernel32.dll")
var lockFileEx = kernel.NewProc("LockFileEx")
var unlockFileEx = kernel.NewProc("UnlockFileEx")

func lockGuard(handle syscall.Handle, exclusive bool) (syscall.Overlapped, result) {
	var offset syscall.Overlapped
	flags := uintptr(1) // LOCKFILE_FAIL_IMMEDIATELY
	if exclusive {
		flags |= 2
	}
	ok, _, err := lockFileEx.Call(uintptr(handle), flags, 0, 1, 0, uintptr(unsafe.Pointer(&offset)))
	switch {
	case ok != 0:
		return offset, completed
	case err == syscall.Errno(33): // ERROR_LOCK_VIOLATION
		return offset, guardBusy
	default:
		return offset, unverified
	}
}

func unlockGuard(handle syscall.Handle, offset *syscall.Overlapped) {
	unlockFileEx.Call(uintptr(handle), 0, 1, 0, uintptr(unsafe.Pointer(offset)))
}
