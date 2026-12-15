package cacheauth

import (
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

const testSID = "S-1-5-21-123-456-789-1001"

type revokeScheduler struct {
	scheduler
	folder, task, enabled     bool
	drainErr, deleteFolderErr error
}

func (m *revokeScheduler) verifyFolder(string) error {
	if !m.folder {
		return errTaskObjectMissing
	}
	return nil
}

func (m *revokeScheduler) verifyTask(string, string, bool) (string, bool, error) {
	if !m.task {
		return "", false, errTaskObjectMissing
	}
	if !m.enabled {
		return "disabled hash", false, nil
	}
	return "enabled hash", true, nil
}

func (m *revokeScheduler) disableAndDrain() error {
	m.enabled = false
	return m.drainErr
}

func (m *revokeScheduler) deleteTask() error {
	m.task = false
	return nil
}

func (m *revokeScheduler) deleteFolder() error {
	if m.deleteFolderErr == nil {
		m.folder = false
	}
	return m.deleteFolderErr
}

func TestRevokeRetriesAfterDisableAndAfterDelete(t *testing.T) {
	blocked := errors.New("simulated interruption")
	m := &revokeScheduler{folder: true, task: true, enabled: true, drainErr: blocked, deleteFolderErr: blocked}
	retry := func(hash string) error { return revokeTask(m, testSID, filepath.Join(`C:\Windows`, rootName), hash) }
	if err := retry(""); err == nil || !m.enabled {
		t.Fatal("a task without a record must not be modified")
	}
	if err := retry("wrong hash"); err == nil || !m.enabled {
		t.Fatal("a changed enabled task must not be modified")
	}
	if err := retry("enabled hash"); !errors.Is(err, blocked) || m.enabled || !m.task {
		t.Fatalf("drain failure did not leave the task disabled: %+v, %v", m, err)
	}
	m.drainErr = nil
	if err := retry("enabled hash"); !errors.Is(err, blocked) || m.task || !m.folder {
		t.Fatalf("folder removal failure did not leave only the folder: %+v, %v", m, err)
	}
	m.deleteFolderErr = nil
	if err := retry("enabled hash"); err != nil || m.folder {
		t.Fatalf("could not finish revocation without a task: %+v, %v", m, err)
	}
	if err := retry(""); err != nil {
		t.Fatalf("revocation of absent deployment: %v", err)
	}
}

func TestRevokeKeepsRecordUntilHelperRemovalSucceeds(t *testing.T) {
	files := map[string]bool{helperName: true, recordName: true, guardName: true}
	blocked := errors.New("simulated open file")
	block := helperName
	remove := func(name string) error {
		if name == block {
			return blocked
		}
		if !files[name] {
			return os.ErrNotExist
		}
		delete(files, name)
		return nil
	}
	if err := removeRevokedFiles(true, remove); !errors.Is(err, blocked) || !files[recordName] {
		t.Fatalf("helper removal failure lost the record: %v, %v", files, err)
	}
	block = recordName
	if err := removeRevokedFiles(true, remove); !errors.Is(err, blocked) || files[helperName] {
		t.Fatalf("expected only the record and guard: %v, %v", files, err)
	}
	block = ""
	if err := removeRevokedFiles(true, remove); err != nil || len(files) != 1 || !files[guardName] {
		t.Fatalf("could not finish revocation without the helper: %v, %v", files, err)
	}
	files[helperName] = true
	if err := removeRevokedFiles(false, remove); err != nil || len(files) != 1 || !files[guardName] {
		t.Fatalf("could not remove the legacy orphaned helper: %v, %v", files, err)
	}
}

func TestProtectedDescriptorsAndStagedFileChecks(t *testing.T) {
	for _, sddl := range []string{taskACL(testSID), pipeACL(testSID), directoryACL, executeACL, readACL} {
		if err := verifySDDL(sddl, sddl); err != nil {
			t.Fatal(err)
		}
		if err := verifySDDL(sddl+"(A;;GW;;;AU)", sddl); err == nil {
			t.Fatalf("accepted unexpected write permission: %s", sddl)
		}
	}
	sd, err := windows.SecurityDescriptorFromString(taskACL(testSID))
	if err != nil {
		t.Fatal(err)
	}
	_, _, entries, err := descriptor(sd)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.sid == testSID &&
			(entry.mask&windows.FILE_EXECUTE == 0 ||
				entry.mask&(windows.FILE_WRITE_DATA|windows.FILE_APPEND_DATA|windows.DELETE|windows.WRITE_DAC|windows.WRITE_OWNER) != 0) {
			t.Fatalf("task client must have execute without modification rights: %#x", entry.mask)
		}
	}
	if err := verifySDDL(taskACL("S-1-5-21-123-456-789-1002"), taskACL(testSID)); err == nil {
		t.Fatal("accepted task ACL for a different user")
	}
	if err := verifySDDL("O:"+testSID+"D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;0x1200a9;;;AU)", executeACL); err == nil {
		t.Fatal("accepted a user-owned deployer")
	}

	// Exercise the actual Win32 file checks under the current, ordinary token.
	// Use a test owner because this test must not set a privileged file owner.
	sid, err := CurrentSID()
	if err != nil {
		t.Fatal(err)
	}
	acl := "O:" + sid + "D:P(A;;FA;;;" + sid + ")"
	path := filepath.Join(t.TempDir(), deployer)
	if err := saveNew(path, []byte("fixture, not an executable"), acl, func() {}); err != nil {
		t.Fatal(err)
	}
	if f, err := inspectPath(path, false, 0, acl); err != nil {
		t.Fatal(err)
	} else {
		f.Close()
	}
	if f, err := inspectPath(path, false, 0, executeACL); err == nil {
		f.Close()
		t.Fatal("accepted a user-owned executable as the protected deployer")
	}
	if err := os.Link(path, path+".link"); err != nil {
		t.Fatal(err)
	}
	if f, err := inspectPath(path, false, 0, acl); err == nil {
		f.Close()
		t.Fatal("accepted a multiply linked executable")
	}
}

func TestCacheTaskRequiresFixedActionAndNoTriggers(t *testing.T) {
	dir := filepath.Join(`C:\Windows`, rootName)
	valid := taskXML(dir)
	if enabled, err := checkTaskXML(valid, dir, false); err != nil || !enabled {
		t.Fatalf("valid task XML: %v, %v", enabled, err)
	}
	for _, text := range []string{
		strings.Replace(valid, "</Command>", "</Command><Arguments>unexpected</Arguments>", 1),
		strings.Replace(valid, "<Actions", "<Triggers><BootTrigger/></Triggers><Actions", 1),
		strings.Replace(valid, "IgnoreNew", "Parallel", 1),
		strings.Replace(valid, helperName, "another.exe", 1),
	} {
		if _, err := checkTaskXML(text, dir, true); err == nil {
			t.Fatal("accepted a task outside the fixed policy")
		}
	}
}

func TestInstancePipeAndBoundedReceipt(t *testing.T) {
	sid, err := CurrentSID()
	if err != nil {
		t.Fatal(err)
	}
	newPipe := func() string {
		t.Helper()
		id, err := windows.GenerateGUID()
		if err != nil {
			t.Fatal(err)
		}
		return instancePipe(id)
	}
	name := newPipe()
	acl := "O:" + sid + "D:P(A;;FA;;;" + sid + ")"
	authenticate := func(h windows.Handle) error {
		sd, err := windows.GetSecurityInfo(h, windows.SE_KERNEL_OBJECT, ownerInfo)
		if err != nil {
			return err
		}
		return matchDescriptor(sd, acl, true)
	}
	ran := make(chan struct{}, 1)
	done := make(chan Result, 1)
	go func() {
		done <- serve(name, acl, time.Now().Add(3*time.Second), func(h windows.Handle) bool {
			return pipeClientSID(h, sid)
		}, func(policy uint32, _ time.Time, _ func() bool) Result {
			if policy != version {
				t.Error("wrong policy")
			}
			ran <- struct{}{}
			return Partial
		})
	}()
	if h, err := openClient(newPipe(), authenticate, time.Now().Add(75*time.Millisecond)); !errors.Is(err, os.ErrDeadlineExceeded) {
		if err == nil {
			windows.CloseHandle(h)
		}
		t.Fatalf("wrong instance produced a pipe or unexpected error: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	h, err := openClient(name, authenticate, deadline)
	if err != nil {
		t.Fatal(err)
	}
	result, err := clientExchange(h, deadline)
	windows.CloseHandle(h)
	if err != nil || result != Partial || <-done != Partial || len(ran) != 1 {
		t.Fatalf("valid receipt: %v, %v", result, err)
	}

	name = newPipe()
	go func() {
		done <- serve(name, acl, time.Now().Add(time.Second), func(windows.Handle) bool { return true },
			func(uint32, time.Time, func() bool) Result {
				t.Error("expired permit reached cleanup")
				return Completed
			})
	}()
	deadline = time.Now().Add(time.Second)
	h, err = openClient(name, authenticate, deadline)
	if err != nil {
		t.Fatal(err)
	}
	var expired [requestSize]byte
	binary.LittleEndian.PutUint32(expired[:4], version)
	binary.LittleEndian.PutUint64(expired[36:], uint64(time.Now().Add(-time.Second).UnixNano()))
	err = writeMessage(h, expired[:], deadline)
	windows.CloseHandle(h)
	if err != nil || <-done != TimedOut {
		t.Fatalf("expired permit was not rejected: %v", err)
	}
}

func TestClientRejectsWrongChallenge(t *testing.T) {
	t.Run("nonce", func(t *testing.T) { rejectWrongReceipt(t, 4) })
	t.Run("full-receipt-for-standby", func(t *testing.T) { rejectWrongReceipt(t, 0) })
}

func rejectWrongReceipt(t *testing.T, mismatch int) {
	id, err := windows.GenerateGUID()
	if err != nil {
		t.Fatal(err)
	}
	name := instancePipe(id)
	h, err := windows.CreateNamedPipe(windows.StringToUTF16Ptr(name),
		windows.PIPE_ACCESS_DUPLEX|windows.FILE_FLAG_OVERLAPPED|windows.FILE_FLAG_FIRST_PIPE_INSTANCE,
		windows.PIPE_TYPE_MESSAGE|windows.PIPE_READMODE_MESSAGE|windows.PIPE_REJECT_REMOTE_CLIENTS,
		1, responseSize, requestSize, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	deadline := time.Now().Add(2 * time.Second)
	serverDone := make(chan error, 1)
	go func() {
		if _, err := ioUntil(h, deadline, func(o *windows.Overlapped) error {
			return windows.ConnectNamedPipe(h, o)
		}); err != nil {
			serverDone <- err
			return
		}
		request, err := readMessage(h, requestSize, deadline)
		if err != nil {
			serverDone <- err
			return
		}
		var wrong [responseSize]byte
		copy(wrong[:36], request[:36])
		wrong[mismatch] ^= 1
		binary.LittleEndian.PutUint32(wrong[36:], uint32(Completed))
		serverDone <- writeMessage(h, wrong[:], deadline)
	}()
	client, err := openClient(name, func(windows.Handle) error { return nil }, deadline)
	if err != nil {
		<-serverDone
		t.Fatal(err)
	}
	result, err := exchange(client, deadline, standbyVersion)
	windows.CloseHandle(client)
	if serverErr := <-serverDone; serverErr != nil || result != Unverified || err == nil {
		t.Fatalf("false-success receipt: %v, %v (server: %v)", result, err, serverErr)
	}
}
