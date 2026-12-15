package cacheauth

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"
)

type Status struct {
	Staged, Authorized, Damaged, CanRevoke bool
}

// Inspect is read-only. Every invocation revalidates independently.
func Inspect() Status {
	s, err := systemPaths()
	if err != nil {
		return Status{Damaged: true}
	}
	defer s.close()
	_, stageErr := trustedAdminEntry(s, deployer)
	status := Status{Staged: stageErr == nil}
	legacy := false
	if errors.Is(stageErr, os.ErrNotExist) {
		_, legacyErr := trustedAdminEntry(s, oldDeployer)
		legacy = legacyErr == nil
	}
	err = verifyAuthorization(s)
	status.Authorized = err == nil
	status.Damaged = !status.Authorized && !errors.Is(err, ErrUnavailable)
	status.CanRevoke = (status.Authorized || status.Damaged) && (status.Staged || legacy)
	return status
}

func verifyAuthorization(s *systemPath) error {
	sid, err := CurrentSID()
	if err != nil {
		return err
	}
	manager, err := openScheduler()
	if err != nil {
		return err
	}
	defer manager.close()
	d, _, err := readAuthorization(s, sid, manager)
	if err != nil {
		return err
	}
	return verifyInvocationTask(manager, s, d)
}

type shellExecuteInfo struct {
	size, mask              uint32
	window                  uintptr
	verb, file, params, dir *uint16
	show                    int32
	instance, idList        uintptr
	class                   *uint16
	classKey                uintptr
	hotKey                  uint32
	icon                    uintptr
	process                 windows.Handle
}

func RequestAdmin(window uintptr, action string) error {
	if action != "grant" && action != "revoke" {
		return errors.New("invalid cache administrator operation")
	}
	sid, err := CurrentSID()
	if err != nil {
		return err
	}
	if !ValidUser(sid) {
		return errors.New("cache authorization requires an individual account SID")
	}
	s, err := systemPaths()
	if err != nil {
		return err
	}
	defer s.close()
	staged, err := trustedAdminEntry(s, deployer)
	if action == "revoke" && errors.Is(err, os.ErrNotExist) {
		staged, err = trustedAdminEntry(s, oldDeployer)
	}
	if err != nil {
		return fmt.Errorf("trusted administrator component unavailable: %w", err)
	}
	process, err := launchTrusted(window, staged, action+" "+sid)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(process)
	code, err := waitAdmin(process, windows.INFINITE)
	if err != nil {
		return err
	}
	switch code {
	case 0:
		return nil
	case uint32(windows.ERROR_CANCELLED):
		return windows.ERROR_CANCELLED
	default:
		return fmt.Errorf("administrator operation did not complete (exit %d); see the administrator dialog", code)
	}
}

func launchTrusted(window uintptr, staged *os.File, parameters string) (windows.Handle, error) {
	info := shellExecuteInfo{
		mask: 0x40 | 0x100 | 0x400, window: window, // retain process, no async, suppress shell error UI
		verb: windows.StringToUTF16Ptr("runas"), file: windows.StringToUTF16Ptr(staged.Name()),
		params: windows.StringToUTF16Ptr(parameters),
		dir:    windows.StringToUTF16Ptr(filepath.Dir(staged.Name())), show: 1,
	}
	info.size = uint32(unsafe.Sizeof(info))
	shell := windows.NewLazySystemDLL("shell32.dll").NewProc("ShellExecuteExW")
	ok, _, err := shell.Call(uintptr(unsafe.Pointer(&info)))
	if ok == 0 {
		return 0, err
	}
	if info.process == 0 {
		return 0, errors.New("administrator process handle unavailable")
	}
	return info.process, nil
}

func waitAdmin(process windows.Handle, budget uint32) (uint32, error) {
	status, err := windows.WaitForSingleObject(process, budget)
	if err == nil && status == uint32(windows.WAIT_TIMEOUT) {
		return 0, os.ErrDeadlineExceeded
	}
	if err != nil || status != windows.WAIT_OBJECT_0 {
		return 0, errors.New("could not confirm administrator operation")
	}
	var code uint32
	err = windows.GetExitCodeProcess(process, &code)
	return code, err
}
