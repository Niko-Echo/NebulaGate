package cacheauth

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

type deployment struct {
	SID, HelperSHA256, TaskSHA256 string
}

func readDeployment(s *systemPath) (deployment, error) {
	var d deployment
	if _, err := s.open(s.root, true, 0, directoryACL); err != nil {
		return d, err
	}
	f, err := s.open(filepath.Join(s.root, recordName), false, windows.GENERIC_READ, readACL)
	if err != nil {
		return d, err
	}
	data, err := io.ReadAll(io.LimitReader(f, 1025))
	if err != nil {
		return d, err
	}
	if len(data) > 1024 || json.Unmarshal(data, &d) != nil || !ValidUser(d.SID) ||
		len(d.HelperSHA256) != 64 || len(d.TaskSHA256) != 64 {
		return deployment{}, errors.New("invalid cache deployment record")
	}
	return d, nil
}

func verifyFiles(s *systemPath, d deployment) (*os.File, error) {
	helper, err := s.open(filepath.Join(s.root, helperName), false, windows.GENERIC_READ, executeACL)
	if err != nil {
		return nil, err
	}
	sum, err := fileDigest(helper)
	if err != nil {
		return nil, err
	}
	if sum != d.HelperSHA256 {
		return nil, errors.New("installed cache helper SHA-256 mismatch")
	}
	return s.open(filepath.Join(s.root, guardName), false, windows.GENERIC_READ, readACL)
}

func install(s *systemPath, sid string, helper []byte, manager scheduler) (err error) {
	mark := len(s.handles)
	sa, err := attributes(directoryACL)
	if err != nil {
		return err
	}
	err = windows.CreateDirectory(windows.StringToUTF16Ptr(s.root), sa)
	newRoot := err == nil
	if !newRoot && !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		return err
	}
	var made []string
	var folder, task, activated bool
	defer func() {
		if activated {
			return
		}
		// The helper cannot open a valid deployment until the record is written.
		s.closeSince(mark)
		var rollback error
		if task {
			rollback = errors.Join(rollback, manager.deleteTask())
		}
		if folder {
			rollback = errors.Join(rollback, manager.deleteFolder())
		}
		for i := len(made) - 1; i >= 0; i-- {
			rollback = errors.Join(rollback, os.Remove(made[i]))
		}
		if newRoot {
			rollback = errors.Join(rollback, os.Remove(s.root))
		}
		if rollback != nil {
			err = errors.Join(err, fmt.Errorf("deployment rollback incomplete: %w", rollback))
		}
	}()
	if _, err := s.open(s.root, true, windows.GENERIC_READ, directoryACL); err != nil {
		return err
	}
	if !newRoot {
		names, err := os.ReadDir(s.root)
		if err != nil {
			return err
		}
		if len(names) != 1 || names[0].Name() != guardName {
			return errors.New("existing cache directory must contain only the retained guard")
		}
		if _, err := s.open(filepath.Join(s.root, guardName), false, windows.GENERIC_READ, readACL); err != nil {
			return err
		}
	}
	write := func(name string, data []byte, acl string) error {
		path := filepath.Join(s.root, name)
		return saveNew(path, data, acl, func() { made = append(made, path) })
	}
	if err := write(helperName, helper, executeACL); err != nil {
		return err
	}
	if newRoot {
		if err := write(guardName, nil, readACL); err != nil {
			return err
		}
	}
	d := deployment{SID: sid, HelperSHA256: digest(helper)}
	if _, err := verifyFiles(s, d); err != nil {
		return err
	}
	if err := manager.createFolder(sid); err != nil {
		return err
	}
	folder = true
	if err := manager.verifyFolder(sid); err != nil {
		return err
	}
	if err := manager.register(sid, s.root); err != nil {
		return err
	}
	task = true
	d.TaskSHA256, _, err = manager.verifyTask(sid, s.root, false)
	if err != nil {
		return err
	}
	data, err := json.Marshal(d)
	if err != nil {
		return err
	}
	if err := write(recordName, data, readACL); err != nil {
		return err
	}
	if got, err := readDeployment(s); err != nil || got != d {
		return errors.Join(errors.New("deployment record could not be verified"), err)
	}
	activated = true
	return nil
}

func revoke(s *systemPath, sid string, manager scheduler) error {
	mark := len(s.handles)
	d, err := readDeployment(s)
	hasRecord := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if hasRecord && d.SID != sid {
		return errors.New("requested SID does not match the deployed SID")
	}
	if err := revokeTask(manager, sid, s.root, d.TaskSHA256); err != nil {
		return err
	}
	// Model supervisors may run through revocation; keep the protected guard
	// and leave the record until all other removals have succeeded.
	defer s.closeSince(mark)
	return removeRevokedFiles(hasRecord, func(name string) error {
		path := filepath.Join(s.root, name)
		if name == helperName {
			// Also check an orphaned helper left by earlier deployments that
			// removed the record before removing the binary.
			if _, err := s.open(path, false, 0, executeACL); err != nil {
				return err
			}
		}
		s.closeSince(mark)
		return os.Remove(path)
	})
}

func revokeTask(manager scheduler, sid, root, taskHash string) error {
	if err := manager.verifyFolder(sid); err != nil {
		if errors.Is(err, errTaskObjectMissing) {
			return nil
		}
		return err
	}
	sum, enabled, err := manager.verifyTask(sid, root, true)
	switch {
	case errors.Is(err, errTaskObjectMissing):
	case err != nil:
		return err
	default:
		if taskHash == "" || (enabled && sum != taskHash) {
			return errors.New("cache task does not match the protected deployment")
		}
		// Disable first, then let an in-flight kernel operation drain.
		if err := manager.disableAndDrain(); err != nil {
			return err
		}
		if err := manager.deleteTask(); err != nil {
			return err
		}
	}
	if err := manager.deleteFolder(); err != nil {
		return fmt.Errorf("task removed, folder removal failed: %w", err)
	}
	return nil
}

func removeRevokedFiles(hasRecord bool, remove func(string) error) error {
	if err := remove(helperName); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("task removed, helper removal failed: %w", err)
	}
	if hasRecord {
		if err := remove(recordName); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("task removed, deployment record removal failed: %w", err)
		}
	}
	return nil
}

func trustedAdminEntry(s *systemPath, name string) (*os.File, error) {
	parent := filepath.Join(s.windows, adminName)
	if _, err := s.open(parent, true, 0, directoryACL); err != nil {
		return nil, err
	}
	return s.open(filepath.Join(parent, name), false, windows.GENERIC_READ, executeACL)
}

// Stage publishes the fixed, embedded administrator component. Its caller
// must already have been authenticated and installed by the administrator.
// It accepts no source path or bytes from the installing account at runtime.
func Stage(payload []byte) error {
	return stageInstalled(deployer, payload)
}

// StageManual is called during product installation, independently of any
// persistent authorization. It publishes only the one-time cleanup entry.
func StageManual(payload []byte) error {
	return stageInstalled(manualEntry, payload)
}

// StageProduct adds the deployment entry without replacing a previously
// installed, protected one-time entry. Both payloads come from CacheStage.
func StageProduct(manual, provision []byte) error {
	if !windows.GetCurrentProcessToken().IsElevated() || len(manual) == 0 || len(provision) == 0 {
		return errors.New("trusted administrator deployment and embedded components required")
	}
	s, err := systemPaths()
	if err != nil {
		return err
	}
	defer s.close()
	if _, err = trustedAdminEntry(s, manualEntry); errors.Is(err, os.ErrNotExist) {
		err = stage(s, manualEntry, manual, nil)
	}
	if err != nil {
		return err
	}
	return stage(s, provisioner, provision, nil)
}

func stageInstalled(name string, payload []byte) error {
	if !windows.GetCurrentProcessToken().IsElevated() || len(payload) == 0 {
		return errors.New("trusted administrator deployment and embedded component required")
	}
	s, err := systemPaths()
	if err != nil {
		return err
	}
	defer s.close()
	return stage(s, name, payload, nil)
}

func stage(s *systemPath, name string, payload []byte, beforePublish func() error) error {
	parent := filepath.Join(s.windows, adminName)
	sa, err := attributes(directoryACL)
	if err != nil {
		return err
	}
	if err := windows.CreateDirectory(windows.StringToUTF16Ptr(parent), sa); err != nil &&
		!errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		return err
	}
	if _, err := s.open(parent, true, 0, directoryACL); err != nil {
		return err
	}
	path := filepath.Join(parent, name)
	expected := digest(payload)
	verify := func(path string) error {
		f, err := inspectPath(path, false, windows.GENERIC_READ, executeACL)
		if err != nil {
			return err
		}
		defer f.Close()
		return verifyComponentHash(f, expected)
	}
	if err := verify(path); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	temp := filepath.Join(parent, "stage-"+rand.Text()+".tmp")
	created := false
	defer func() {
		if created {
			_ = os.Remove(temp)
		}
	}()
	if err := saveNew(temp, payload, executeACL, func() { created = true }); err != nil {
		return err
	}
	if err := verify(temp); err != nil {
		return err
	}
	if beforePublish != nil {
		if err := beforePublish(); err != nil {
			return err
		}
	}
	err = windows.MoveFileEx(windows.StringToUTF16Ptr(temp), windows.StringToUTF16Ptr(path), windows.MOVEFILE_WRITE_THROUGH)
	if err != nil && !errors.Is(err, windows.ERROR_ALREADY_EXISTS) && !errors.Is(err, windows.ERROR_FILE_EXISTS) {
		return err
	}
	return verify(path)
}

func verifyComponentHash(f *os.File, expected string) error {
	sum, err := fileDigest(f)
	if err != nil {
		return err
	}
	if sum != expected {
		return errors.New("protected component SHA-256 mismatch; managed maintenance required")
	}
	return nil
}

func openAdmin(name string) (*systemPath, *os.File, error) {
	if !windows.GetCurrentProcessToken().IsElevated() {
		return nil, nil, errors.New("administrator token required")
	}
	s, err := systemPaths()
	if err != nil {
		return nil, nil, err
	}
	staged, err := trustedAdminEntry(s, name)
	if err == nil {
		exe, exeErr := os.Executable()
		if exeErr != nil || !strings.EqualFold(exe, staged.Name()) {
			err = errors.New("administrator entry must run from the fixed protected staging path")
		}
	}
	if err == nil {
		err = windows.LockFileEx(windows.Handle(staged.Fd()), 3, 0, 1, 0, &windows.Overlapped{Offset: 1 << 30})
		if err != nil {
			err = fmt.Errorf("another administrator operation is active: %w", err)
		}
	}
	if err != nil {
		s.close()
		return nil, nil, err
	}
	return s, staged, nil
}

// Admin validates its own protected staging location before attempting COM
// registration. The launcher never elevates an executable from the ZIP.
func Admin(action, sid string, helper []byte, confirm func(string) bool) error {
	if (action != "grant" && action != "revoke") || !ValidUser(sid) {
		return errors.New("invalid administrator deployment invocation")
	}
	s, staged, err := openAdmin(deployer)
	if err != nil {
		return err
	}
	defer s.close()
	if len(helper) == 0 {
		return errors.New("embedded helper missing")
	}
	stagedHash, err := fileDigest(staged)
	if err != nil {
		return err
	}
	message := fmt.Sprintf("Operation: %s\nAccount SID: %s\nTask: \\%s\\%s\nDeployer SHA-256:\n%s\nNative helper: %s\nEmbedded helper SHA-256:\n%s\n\nContinue only if these match the components and account you approved on this trusted machine.",
		action, sid, rootName, taskName, stagedHash, filepath.Join(s.root, helperName), digest(helper))
	if !confirm(message) {
		return windows.ERROR_CANCELLED
	}
	manager, err := openScheduler()
	if err != nil {
		return err
	}
	defer manager.close()
	if action == "grant" {
		return install(s, sid, helper, manager)
	}
	return revoke(s, sid, manager)
}
