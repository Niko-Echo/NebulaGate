package cacheauth

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"golang.org/x/sys/windows"
)

type Result uint32

const (
	Completed Result = 0x4c430100 + iota
	Partial
	Failed
	GuardBusy
	TimedOut
	Unverified
	InvalidInvocation
)

const (
	pipePrefix = `\\.\pipe\NativeLauncher.Cache.V2.`
	mutexName  = `Global\NativeLauncher.Cache.Model.V1`
	mutexACL   = "D:P(A;;0x120001;;;AU)(A;;0x1f0001;;;SY)(A;;0x1f0001;;;BA)(A;;RC;;;OW)"
	// The request contains only a version, challenge and deadline. It may
	// initiate the fixed policy, never supply arguments to that policy.
	requestSize    = 44
	responseSize   = 40
	callBudget     = 8 * time.Second
	version        = uint32(2)
	standbyVersion = uint32(3) // distinct challenge domain; V2 helpers reject it
)

func instancePipe(id windows.GUID) string {
	return pipePrefix + id.String()
}

func pipeACL(sid string) string {
	// FILE_CREATE_PIPE_INSTANCE aliases FILE_APPEND_DATA (0x4). Never grant it
	// to the client, including via GENERIC_WRITE. The pipe driver adds
	// FILE_READ_ATTRIBUTES (0x80) to the access check of every client open,
	// so the client ACE must grant it: without 0x80 the client is denied even
	// though its requested mask (READ_CONTROL|SYNCHRONIZE|read|write) is fully
	// granted.
	return "O:SYD:P(A;;FA;;;SY)(A;;0x120083;;;" + sid + ")"
}

func ioUntil(h windows.Handle, deadline time.Time, start func(*windows.Overlapped) error) (uint32, error) {
	if !time.Now().Before(deadline) {
		return 0, os.ErrDeadlineExceeded
	}
	event, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return 0, err
	}
	defer windows.CloseHandle(event)
	overlap := windows.Overlapped{HEvent: event}
	err = start(&overlap)
	if errors.Is(err, windows.ERROR_PIPE_CONNECTED) {
		return 0, nil
	}
	if err != nil && !errors.Is(err, windows.ERROR_IO_PENDING) {
		return 0, err
	}
	ms := max(1, time.Until(deadline).Milliseconds()+1)
	status, waitErr := windows.WaitForSingleObject(event, uint32(ms))
	var n uint32
	if waitErr != nil || status != windows.WAIT_OBJECT_0 {
		_ = windows.CancelIoEx(h, &overlap)
		// Keep the OVERLAPPED and the buffer alive until cancellation completes.
		_ = windows.GetOverlappedResult(h, &overlap, &n, true)
		return 0, os.ErrDeadlineExceeded
	}
	err = windows.GetOverlappedResult(h, &overlap, &n, false)
	return n, err
}

func readMessage(h windows.Handle, length int, deadline time.Time) ([]byte, error) {
	buffer := make([]byte, length+1)
	n, err := ioUntil(h, deadline, func(o *windows.Overlapped) error {
		return windows.ReadFile(h, buffer, nil, o)
	})
	if err != nil {
		return nil, err
	}
	if !time.Now().Before(deadline) {
		return nil, os.ErrDeadlineExceeded
	}
	if n != uint32(length) {
		return nil, errors.New("unexpected cache pipe message size")
	}
	return buffer[:n], nil
}

func writeMessage(h windows.Handle, data []byte, deadline time.Time) error {
	n, err := ioUntil(h, deadline, func(o *windows.Overlapped) error {
		return windows.WriteFile(h, data, nil, o)
	})
	if err == nil && n != uint32(len(data)) {
		return errors.New("incomplete cache pipe message")
	}
	return err
}

func openClient(name string, authenticate func(windows.Handle) error, deadline time.Time) (windows.Handle, error) {
	for time.Now().Before(deadline) {
		h, err := windows.CreateFile(windows.StringToUTF16Ptr(name),
			windows.READ_CONTROL|windows.SYNCHRONIZE|windows.FILE_READ_DATA|windows.FILE_WRITE_DATA,
			0, nil, windows.OPEN_EXISTING,
			windows.FILE_FLAG_OVERLAPPED|windows.SECURITY_SQOS_PRESENT|windows.SECURITY_IDENTIFICATION, 0)
		if err == nil {
			if err := authenticate(h); err != nil {
				windows.CloseHandle(h)
				return 0, err
			}
			return h, nil
		}
		if !errors.Is(err, windows.ERROR_FILE_NOT_FOUND) && !errors.Is(err, windows.ERROR_PIPE_BUSY) {
			return 0, err
		}
		time.Sleep(25 * time.Millisecond)
	}
	return 0, os.ErrDeadlineExceeded
}

func clientExchange(h windows.Handle, deadline time.Time) (Result, error) {
	return exchange(h, deadline, version)
}

func exchange(h windows.Handle, deadline time.Time, policy uint32) (Result, error) {
	var request [requestSize]byte
	binary.LittleEndian.PutUint32(request[:4], policy)
	if _, err := rand.Read(request[4:36]); err != nil {
		return Unverified, err
	}
	binary.LittleEndian.PutUint64(request[36:], uint64(deadline.UnixNano()))
	if err := writeMessage(h, request[:], deadline); err != nil {
		return Unverified, err
	}
	reply, err := readMessage(h, responseSize, deadline)
	if err != nil {
		return Unverified, err
	}
	if !bytes.Equal(reply[:36], request[:36]) {
		return Unverified, errors.New("cache report did not match the invocation challenge")
	}
	result := Result(binary.LittleEndian.Uint32(reply[36:]))
	if result < Completed || result > Unverified {
		return Unverified, errors.New("invalid cache report status")
	}
	return result, nil
}

func verifyInvocationTask(manager scheduler, s *systemPath, d deployment) error {
	if err := manager.verifyFolder(d.SID); err != nil {
		return err
	}
	sum, _, err := manager.verifyTask(d.SID, s.root, false)
	if err != nil {
		return err
	}
	if sum != d.TaskSHA256 {
		return errors.New("cache task definition changed")
	}
	return nil
}

func invoke(manager scheduler, s *systemPath, d deployment, deadline time.Time, policy uint32) (Result, error) {
	if err := verifyInvocationTask(manager, s, d); err != nil {
		return Unverified, err
	}
	if !time.Now().Before(deadline) {
		return Unverified, os.ErrDeadlineExceeded
	}
	instance, err := manager.run()
	if err != nil {
		return Unverified, err
	}
	h, err := openClient(instancePipe(instance), func(h windows.Handle) error {
		sd, err := windows.GetSecurityInfo(h, windows.SE_KERNEL_OBJECT, ownerInfo)
		if err != nil {
			return err
		}
		return matchDescriptor(sd, pipeACL(d.SID), true)
	}, deadline)
	if err != nil {
		return Unverified, err
	}
	defer windows.CloseHandle(h)
	return exchange(h, deadline, policy)
}

func Run() (Result, error) {
	return runPolicy(version)
}

// Pinned by the release build in addition to the protected deployment record.
var standbyHelperSHA256 string

func RunCoResident() (Result, error) {
	return runPolicy(standbyVersion)
}

func runPolicy(policy uint32) (Result, error) {
	deadline := time.Now().Add(callBudget)
	s, err := systemPaths()
	if err != nil {
		return Unverified, err
	}
	defer s.close()
	sid, err := CurrentSID()
	if err != nil {
		return Unverified, err
	}
	manager, err := openScheduler()
	if err != nil {
		return Unverified, err
	}
	defer manager.close()
	d, _, err := readAuthorization(s, sid, manager)
	if err != nil {
		return Unverified, err
	}
	if policy == standbyVersion && d.HelperSHA256 != standbyHelperSHA256 {
		return Unverified, errors.New("matching protected standby helper upgrade required")
	}
	return invoke(manager, s, d, deadline, policy)
}

// A missing record only permits fallback if there are no remnants of a
// grant (apart from the guard intentionally retained after revocation).
func readAuthorization(s *systemPath, sid string, manager scheduler) (deployment, *os.File, error) {
	d, err := readDeployment(s)
	if err == nil {
		if sid != d.SID {
			return d, nil, errors.New("cache authorization belongs to a different account")
		}
		guard, err := verifyFiles(s, d)
		return d, guard, err
	}
	if !errors.Is(err, os.ErrNotExist) {
		return d, nil, err
	}
	var guard *os.File
	_, err = s.open(s.root, true, windows.GENERIC_READ, directoryACL)
	switch {
	case err == nil:
		names, err := os.ReadDir(s.root)
		if err != nil {
			return d, nil, err
		}
		if len(names) != 1 || names[0].Name() != guardName {
			return d, nil, errors.New("incomplete cache authorization on disk")
		}
		guard, err = s.open(filepath.Join(s.root, guardName), false, windows.GENERIC_READ, readACL)
		if err != nil {
			return d, nil, err
		}
	case !errors.Is(err, os.ErrNotExist):
		return d, nil, err
	}
	switch err := manager.verifyFolder(sid); {
	case errors.Is(err, errTaskObjectMissing):
		return d, guard, ErrUnavailable
	case err != nil:
		return d, nil, err
	default:
		return d, nil, errors.New("cache task folder exists without a valid authorization record")
	}
}

var peekPipe = windows.NewLazySystemDLL("kernel32.dll").NewProc("PeekNamedPipe")
var impersonatePipe = windows.NewLazySystemDLL("advapi32.dll").NewProc("ImpersonateNamedPipeClient")

func pipeClientSID(h windows.Handle, expected string) bool {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	ok, _, _ := impersonatePipe.Call(uintptr(h))
	if ok == 0 {
		return false
	}
	defer func() {
		if windows.RevertToSelf() != nil {
			os.Exit(int(Unverified))
		}
	}()
	var token windows.Token
	if windows.OpenThreadToken(windows.CurrentThread(), windows.TOKEN_QUERY, true, &token) != nil {
		return false
	}
	defer token.Close()
	user, err := token.GetTokenUser()
	return err == nil && user.User.Sid.String() == expected
}

func clientPresent(h windows.Handle) bool {
	ok, _, _ := peekPipe.Call(uintptr(h), 0, 0, 0, 0, 0)
	return ok != 0
}

func serve(name, acl string, deadline time.Time, authorize func(windows.Handle) bool, run func(uint32, time.Time, func() bool) Result) Result {
	sa, err := attributes(acl)
	if err != nil {
		return Unverified
	}
	h, err := windows.CreateNamedPipe(windows.StringToUTF16Ptr(name),
		windows.PIPE_ACCESS_DUPLEX|windows.FILE_FLAG_OVERLAPPED|windows.FILE_FLAG_FIRST_PIPE_INSTANCE,
		windows.PIPE_TYPE_MESSAGE|windows.PIPE_READMODE_MESSAGE|windows.PIPE_REJECT_REMOTE_CLIENTS,
		1, responseSize, requestSize, 0, sa)
	if err != nil {
		return Unverified
	}
	defer windows.CloseHandle(h)
	if _, err := ioUntil(h, deadline, func(o *windows.Overlapped) error {
		return windows.ConnectNamedPipe(h, o)
	}); err != nil {
		return Unverified
	}
	request, err := readMessage(h, requestSize, deadline)
	if err != nil || !authorize(h) {
		return InvalidInvocation
	}
	policy := binary.LittleEndian.Uint32(request[:4])
	if policy != version && policy != standbyVersion {
		return InvalidInvocation
	}
	now := time.Now()
	permit := time.Unix(0, int64(binary.LittleEndian.Uint64(request[36:])))
	left := permit.Sub(now)
	if left <= 0 || left > callBudget {
		return TimedOut
	}
	if expires := now.Add(left); expires.Before(deadline) {
		deadline = expires // Convert the bounded wall-clock permit to monotonic time.
	}
	if !clientPresent(h) {
		return Unverified
	}
	result := run(policy, deadline, func() bool { return clientPresent(h) })
	var reply [responseSize]byte
	copy(reply[:36], request[:36])
	binary.LittleEndian.PutUint32(reply[36:], uint32(result))
	if err := writeMessage(h, reply[:], deadline); err != nil {
		return Unverified
	}
	// Do not disconnect an unread response. The client closes on receipt;
	// this wait is bounded even for an uncooperative authorized client.
	for time.Now().Before(deadline) && clientPresent(h) {
		time.Sleep(10 * time.Millisecond)
	}
	return result
}

func lockBootstrap(name string) (func(), Result) {
	sa, err := attributes(mutexACL)
	if err != nil {
		return nil, Unverified
	}
	h, err := windows.CreateMutexEx(sa, windows.StringToUTF16Ptr(name), 0, windows.SYNCHRONIZE|windows.READ_CONTROL|1)
	if err != nil && !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		return nil, Unverified
	}
	sd, err := windows.GetSecurityInfo(h, windows.SE_KERNEL_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil || matchDescriptor(sd, mutexACL, false) != nil {
		windows.CloseHandle(h)
		return nil, Unverified
	}
	wait, err := windows.WaitForSingleObject(h, 0)
	if err != nil || (wait != windows.WAIT_OBJECT_0 && wait != windows.WAIT_ABANDONED) {
		windows.CloseHandle(h)
		if err == nil && wait == uint32(windows.WAIT_TIMEOUT) {
			return nil, GuardBusy
		}
		return nil, Unverified
	}
	return func() {
		windows.ReleaseMutex(h)
		windows.CloseHandle(h)
	}, Completed
}

func withBootstrap(run func() Result) Result {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	release, status := lockBootstrap(mutexName)
	if status != Completed {
		return status
	}
	defer release()
	return run()
}

// ServeInstalled never starts a subprocess or takes a caller-supplied path.
func ServeInstalled() Result {
	sid, err := CurrentSID()
	var session uint32
	if err != nil || sid != "S-1-5-18" ||
		windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &session) != nil || session != 0 {
		return InvalidInvocation
	}
	deadline := time.Now().Add(callBudget)
	s, err := systemPaths()
	if err != nil {
		return Unverified
	}
	defer s.close()
	d, err := readDeployment(s)
	if err != nil {
		return Unverified
	}
	exe, err := os.Executable()
	if err != nil || !strings.EqualFold(exe, filepath.Join(s.root, helperName)) {
		return InvalidInvocation
	}
	guard, err := verifyFiles(s, d)
	if err != nil {
		return Unverified
	}
	manager, err := openScheduler()
	if err != nil {
		return Unverified
	}
	defer manager.close()
	if err := verifyInvocationTask(manager, s, d); err != nil {
		return Unverified
	}
	// The verified SYSTEM task runs only this helper and uses IgnoreNew.
	// A helper without a unique Scheduler instance cannot grant a permit.
	instance, err := manager.soleInstance()
	if err != nil {
		return Unverified
	}
	return serve(instancePipe(instance), pipeACL(d.SID), deadline, func(h windows.Handle) bool {
		return pipeClientSID(h, d.SID)
	}, func(policy uint32, deadline time.Time, connected func() bool) Result {
		if policy == standbyVersion {
			return withResident(mutexName, windows.Handle(guard.Fd()), func() Result {
				return systemPolicy(windows.Handle(guard.Fd()), deadline, connected, true)
			})
		}
		// Mutex ownership is thread-affine. Pin the OS thread until release.
		return withBootstrap(func() Result {
			return systemCleanup(windows.Handle(guard.Fd()), deadline, connected)
		})
	})
}

func ResultReport(result Result, err error) (string, string) {
	if errors.Is(err, ErrUnavailable) {
		return "skipped", ErrUnavailable.Error()
	}
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return "failed", "elevated cleanup did not finish in time"
	}
	if err != nil {
		return "failed", fmt.Sprintf("protected cache authorization could not be verified: %v", err)
	}
	switch result {
	case Completed:
		return "completed", ""
	case Partial:
		return "partial", "some regions or volumes did not complete"
	case Failed:
		return "failed", "no supported region completed"
	case GuardBusy:
		return "skipped", "an owned model is active or starting"
	case TimedOut:
		return "failed", "elevated cleanup did not finish in time"
	default:
		return "failed", "protected cache authorization could not be verified"
	}
}
