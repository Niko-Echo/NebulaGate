package cacheauth

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"time"

	"golang.org/x/sys/windows"
)

const (
	approvalBudget = 60 * time.Second
	manualBudget   = 8 * time.Second
	// This code is specific to the one-time process; it is not a task
	// protocol result.
	approvalExpired Result = 0x4c430200
)

var (
	ErrManualEntryMissing = errors.New("trusted one-time cleanup entry is not installed")
	errApprovalTimeout    = errors.New("UAC approval or elevated launch timed out")
	getTickCount          = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetTickCount64")
)

func ticks() uint64 {
	now, _, _ := getTickCount.Call()
	return uint64(now)
}

func permitRemaining(value string, now uint64) time.Duration {
	expires, err := strconv.ParseUint(value, 10, 64)
	if err != nil || strconv.FormatUint(expires, 10) != value ||
		expires <= now || expires-now > uint64(approvalBudget.Milliseconds()) {
		return 0
	}
	return time.Duration(expires-now) * time.Millisecond
}

// ShellExecuteEx may remain in the Windows consent UI after our wait ends.
// The elevated entry checks its boot-relative permit before doing work.
// If there is a late process handle, the launch worker closes it.
func awaitLaunch(timeout time.Duration, launch func() (windows.Handle, error), closeLate func(windows.Handle)) (windows.Handle, error) {
	type result struct {
		process windows.Handle
		err     error
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	replies := make(chan result)
	done := make(chan struct{})
	defer close(done)
	go func() {
		process, err := launch()
		select {
		case replies <- result{process, err}:
		case <-done:
			if process != 0 {
				closeLate(process)
			}
		}
	}()
	select {
	case reply := <-replies:
		return reply.process, reply.err
	case <-timer.C:
		return 0, errApprovalTimeout
	}
}

func trustedManualEntry(s *systemPath, open func(*systemPath, string) (*os.File, error)) (*os.File, error) {
	entry, err := open(s, manualEntry)
	if errors.Is(err, os.ErrNotExist) {
		// Older managed installations can still use their protected V2 entry.
		entry, err = open(s, deployer)
	}
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrManualEntryMissing
	}
	return entry, err
}

func RequestManual(window uintptr) (Result, error) {
	if windows.GetCurrentProcessToken().IsElevated() {
		return Unverified, errors.New("one-time cleanup requires a non-elevated launcher")
	}
	permit := strconv.FormatUint(ticks()+uint64(approvalBudget.Milliseconds()), 10)
	process, err := awaitLaunch(approvalBudget, func() (windows.Handle, error) {
		s, err := systemPaths()
		if err != nil {
			return 0, err
		}
		defer s.close()
		staged, err := trustedManualEntry(s, trustedAdminEntry)
		if err != nil {
			return 0, err
		}
		if permitRemaining(permit, ticks()) == 0 {
			return 0, errApprovalTimeout
		}
		return launchTrusted(window, staged, "clean-once "+permit)
	}, func(process windows.Handle) { _ = windows.CloseHandle(process) })
	if err != nil {
		return Unverified, err
	}
	defer windows.CloseHandle(process)
	code, err := waitAdmin(process, uint32(manualBudget.Milliseconds()))
	if err == nil && Result(code) != approvalExpired && (Result(code) < Completed || Result(code) > Unverified) {
		err = fmt.Errorf("unexpected one-time helper exit code: %d", code)
	}
	return Result(code), err
}

// ServeManual supports previously installed V2 administrator components.
func ServeManual(permit string) Result {
	return serveManual(permit, deployer)
}

// ServeOneTime is the only operation exposed by the product-installed entry.
func ServeOneTime(permit string) Result {
	return serveManual(permit, manualEntry)
}

// A live administrator operation is required. No caller path or region is accepted.
func serveManual(permit, entry string) Result {
	remaining := permitRemaining(permit, ticks())
	if remaining == 0 {
		return approvalExpired
	}
	// Bound execution relative to Windows process creation, not the point
	// when the process finished initialization or the Scheduler responded.
	var created, exited, kernelTime, userTime windows.Filetime
	if windows.GetProcessTimes(windows.CurrentProcess(), &created, &exited, &kernelTime, &userTime) != nil {
		return Unverified
	}
	now := time.Now()
	age := now.Sub(time.Unix(0, created.Nanoseconds()))
	if age < 0 {
		return Unverified
	}
	remaining = min(remaining, manualBudget-time.Second-age)
	if remaining <= 0 {
		return TimedOut
	}
	deadline := now.Add(remaining)
	s, _, err := openAdmin(entry)
	if err != nil {
		return Unverified
	}
	defer s.close()
	return withBootstrap(func() Result {
		sid, err := CurrentSID()
		if err != nil {
			return Unverified
		}
		manager, err := openScheduler()
		if err != nil {
			return Unverified
		}
		defer manager.close()
		_, guard, err := readAuthorization(s, sid, manager)
		if !errors.Is(err, ErrUnavailable) {
			return Unverified
		}
		var handle windows.Handle
		if guard != nil {
			handle = windows.Handle(guard.Fd())
		}
		return systemCleanup(handle, deadline, func() bool {
			return permitRemaining(permit, ticks()) > 0
		})
	})
}

func ManualReport(result Result, err error) (string, string) {
	switch {
	case errors.Is(err, windows.ERROR_CANCELLED):
		return "cancelled", "UAC was declined"
	case errors.Is(err, errApprovalTimeout), err == nil && result == approvalExpired:
		return "failed", errApprovalTimeout.Error()
	case errors.Is(err, ErrManualEntryMissing):
		return "skipped", ErrManualEntryMissing.Error()
	case errors.Is(err, os.ErrDeadlineExceeded):
		return ResultReport(TimedOut, nil)
	case err != nil:
		return "failed", "one-time administrator operation could not be verified: " + err.Error()
	case result == Unverified:
		return "failed", "one-time administrator operation could not be verified"
	default:
		return ResultReport(result, nil)
	}
}
