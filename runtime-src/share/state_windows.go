package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"
)

func openState() (string, windows.Handle, error) {
	root, err := windows.KnownFolderPath(windows.FOLDERID_LocalAppData, 0)
	if err != nil {
		return "", 0, err
	}
	dir := filepath.Join(root, "LauncherShare")
	if err := ensurePrivateDir(dir); err != nil {
		return "", 0, err
	}
	lockPath, err := windows.UTF16PtrFromString(filepath.Join(dir, "share.lock"))
	if err != nil {
		return "", 0, err
	}
	// An exclusive handle is released by Windows even if the process crashes.
	lock, err := windows.CreateFile(lockPath, windows.GENERIC_WRITE, 0, nil,
		windows.OPEN_ALWAYS, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return "", 0, fmt.Errorf("cannot lock LauncherShare (is another instance running?): %w", err)
	}
	return dir, lock, nil
}

func ensurePrivateDir(dir string) error {
	path, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return err
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	// Protect the directory and its children from inherited access grants.
	sd, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;" + user.User.Sid.String() + ")(A;OICI;FA;;;SY)")
	if err != nil {
		return err
	}
	sa := windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(sa))
	if err := windows.CreateDirectory(path, &sa); err != nil && !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		return err
	}
	attrs, err := windows.GetFileAttributes(path)
	if err != nil {
		return err
	}
	if attrs&windows.FILE_ATTRIBUTE_DIRECTORY == 0 || attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return errors.New("LauncherShare must be an ordinary directory")
	}
	actual, err := windows.GetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	if expected := sd.String(); expected == "" || actual == nil || actual.String() != expected {
		return errors.New("LauncherShare permissions differ from the required private ACL")
	}
	return nil
}
