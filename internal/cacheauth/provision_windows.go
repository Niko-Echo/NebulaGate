package cacheauth

import (
	"errors"
	"fmt"
	"os"
	"strconv"

	"golang.org/x/sys/windows"
)

var ErrProvisionEntryMissing = errors.New("trusted cache deployment entry is not installed")

// Bound by build.ps1 to the exact (optionally signed) entry and its payload.
// Legacy administrator entries remain usable independently.
var provisionerSHA256, provisionedSHA256 string

// RequestDeployment publishes the administrator component only. Both consent
// and deployment share the same boot-relative deadline.
func RequestDeployment(window uintptr) error {
	if windows.GetCurrentProcessToken().IsElevated() {
		return errors.New("component deployment requires a non-elevated launcher")
	}
	if provisionerSHA256 == "" || provisionedSHA256 == "" {
		return ErrProvisionEntryMissing
	}
	permit := strconv.FormatUint(ticks()+uint64(approvalBudget.Milliseconds()), 10)
	process, err := awaitLaunch(approvalBudget, func() (windows.Handle, error) {
		s, err := systemPaths()
		if err != nil {
			return 0, err
		}
		defer s.close()
		entry, err := trustedAdminEntry(s, provisioner)
		if errors.Is(err, os.ErrNotExist) {
			return 0, ErrProvisionEntryMissing
		}
		if err != nil {
			return 0, err
		}
		if err := verifyComponentHash(entry, provisionerSHA256); err != nil {
			return 0, err
		}
		if permitRemaining(permit, ticks()) == 0 {
			return 0, errApprovalTimeout
		}
		return launchTrusted(window, entry, "deploy "+permit)
	}, func(process windows.Handle) { _ = windows.CloseHandle(process) })
	if errors.Is(err, errApprovalTimeout) {
		return os.ErrDeadlineExceeded
	}
	if err != nil {
		return err
	}
	defer windows.CloseHandle(process)
	remaining := permitRemaining(permit, ticks())
	if remaining == 0 {
		return os.ErrDeadlineExceeded
	}
	code, err := waitAdmin(process, uint32(remaining.Milliseconds()))
	if err != nil {
		return err
	}
	switch code {
	case 0:
	case uint32(windows.ERROR_TIMEOUT):
		return os.ErrDeadlineExceeded
	default:
		return fmt.Errorf("protected deployment exited with code %d", code)
	}
	s, err := systemPaths()
	if err != nil {
		return err
	}
	defer s.close()
	entry, err := trustedAdminEntry(s, deployer)
	if err != nil {
		return err
	}
	return verifyComponentHash(entry, provisionedSHA256)
}

// ServeDeployment is the fixed-purpose elevated entry. It accepts no path,
// bytes or account from the caller and never opens Task Scheduler.
func ServeDeployment(permit string, payload []byte) error {
	checkPermit := func() error {
		if permitRemaining(permit, ticks()) == 0 {
			return os.ErrDeadlineExceeded
		}
		return nil
	}
	if err := checkPermit(); err != nil {
		return err
	}
	if len(payload) == 0 {
		return errors.New("embedded administrator component missing")
	}
	s, _, err := openAdmin(provisioner)
	if err != nil {
		return err
	}
	defer s.close()
	if err := checkPermit(); err != nil {
		return err
	}
	return stage(s, deployer, payload, checkPermit)
}
