package cacheauth

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/go-ole/go-ole"
	"github.com/go-ole/go-ole/oleutil"
	"golang.org/x/sys/windows"
)

// TestLiveDiagnosis walks the real installed client chain one stage at a
// time from the current ordinary-user token, then drains the task instance
// and reports the helper's own exit code. Enable with CACHE_LIVE_DIAGNOSE=1;
// it reads the live system installation and starts one real task instance.
func TestLiveDiagnosis(t *testing.T) {
	if os.Getenv("CACHE_LIVE_DIAGNOSE") == "" {
		t.Skip("set CACHE_LIVE_DIAGNOSE=1 to diagnose the live installation")
	}
	bail := func(name string, start time.Time, err error) {
		t.Fatalf("%s: %v (after %v; accessDenied=%v deadline=%v notFound=%v)",
			name, err, time.Since(start).Round(time.Millisecond),
			errors.Is(err, windows.ERROR_ACCESS_DENIED),
			errors.Is(err, os.ErrDeadlineExceeded),
			errors.Is(err, windows.ERROR_FILE_NOT_FOUND))
	}
	ok := func(name string, start time.Time) {
		t.Logf("  OK  %-20s %v", name, time.Since(start).Round(time.Millisecond))
	}
	deadline := time.Now().Add(callBudget)

	start := time.Now()
	s, err := systemPaths()
	if err != nil {
		bail("systemPaths", start, err)
	}
	defer s.close()
	ok("systemPaths", start)

	start = time.Now()
	sid, err := CurrentSID()
	if err != nil {
		bail("CurrentSID", start, err)
	}
	t.Logf("  SID %s", sid)
	ok("CurrentSID", start)

	start = time.Now()
	manager, err := openScheduler()
	if err != nil {
		bail("openScheduler", start, err)
	}
	defer manager.close()
	ok("openScheduler", start)

	start = time.Now()
	d, guard, err := readAuthorization(s, sid, manager)
	if err != nil {
		bail("readAuthorization", start, err)
	}
	guard.Close()
	t.Logf("  deployment SID=%s helper=%s… task=%s…", d.SID, d.HelperSHA256[:8], d.TaskSHA256[:8])
	ok("readAuthorization", start)

	start = time.Now()
	if err := verifyInvocationTask(manager, s, d); err != nil {
		bail("verifyInvocationTask", start, err)
	}
	ok("verifyInvocationTask", start)

	svc, _ := manager.(*taskService)
	if svc != nil {
		start = time.Now()
		group, count, err := svc.instances()
		if err != nil {
			bail("instances(before run)", start, err)
		}
		t.Logf("  instances before run: %d", count)
		group.Release()
	}

	start = time.Now()
	instance, err := manager.run()
	if err != nil {
		bail("manager.run (ITask::Run)", start, err)
	}
	t.Logf("  instance GUID %s", instance.String())
	ok("manager.run (ITask::Run)", start)

	start = time.Now()
	name := instancePipe(instance)
	var pipe windows.Handle
	var lastErr error
	for time.Now().Before(deadline) {
		h, cerr := windows.CreateFile(windows.StringToUTF16Ptr(name),
			windows.READ_CONTROL|windows.SYNCHRONIZE|windows.FILE_READ_DATA|windows.FILE_WRITE_DATA,
			0, nil, windows.OPEN_EXISTING,
			windows.FILE_FLAG_OVERLAPPED|windows.SECURITY_SQOS_PRESENT|windows.SECURITY_IDENTIFICATION, 0)
		if cerr == nil {
			pipe = h
			t.Logf("  CreateFile OK (t=%v)", time.Since(start).Round(time.Millisecond))
			break
		}
		lastErr = cerr
		t.Logf("  CreateFile err=%v accessDenied=%v notFound=%v pipeBusy=%v (t=%v)",
			cerr, errors.Is(cerr, windows.ERROR_ACCESS_DENIED),
			errors.Is(cerr, windows.ERROR_FILE_NOT_FOUND),
			errors.Is(cerr, windows.ERROR_PIPE_BUSY), time.Since(start).Round(time.Millisecond))
		if !errors.Is(cerr, windows.ERROR_FILE_NOT_FOUND) && !errors.Is(cerr, windows.ERROR_PIPE_BUSY) {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if pipe == 0 {
		// The data-bit access check failed; retry with READ_CONTROL|SYNCHRONIZE
		// only, which is enough to read the pipe's security descriptor.
		h, rerr := windows.CreateFile(windows.StringToUTF16Ptr(name),
			windows.READ_CONTROL|windows.SYNCHRONIZE,
			0, nil, windows.OPEN_EXISTING,
			windows.FILE_FLAG_OVERLAPPED|windows.SECURITY_SQOS_PRESENT|windows.SECURITY_IDENTIFICATION, 0)
		if rerr != nil {
			bail("openClient READ_CONTROL probe", start, rerr)
		}
		defer windows.CloseHandle(h)
		t.Logf("  READ_CONTROL-only probe OK (data bits are the denying access)")
		sd, gerr := windows.GetSecurityInfo(h, windows.SE_KERNEL_OBJECT, ownerInfo)
		if gerr != nil {
			bail("GetSecurityInfo(pipe)", start, gerr)
		}
		owner, protected, list, derr := descriptor(sd)
		if derr != nil {
			bail("descriptor(pipe)", start, derr)
		}
		t.Logf("  pipe SD owner=%s protected=%v aceCount=%d", owner, protected, len(list))
		for i, entry := range list {
			t.Logf("  pipe ACE[%d] sid=%s mask=0x%08X flags=0x%02X type=%d", i, entry.sid, entry.mask, entry.flags, entry.typ)
		}
		want, werr := windows.SecurityDescriptorFromString(pipeACL(d.SID))
		if werr != nil {
			bail("SecurityDescriptorFromString(pipeACL)", start, werr)
		}
		wOwner, wProtected, wList, werr := descriptor(want)
		if werr != nil {
			bail("descriptor(expected)", start, werr)
		}
		t.Logf("  expected SD owner=%s protected=%v aceCount=%d", wOwner, wProtected, len(wList))
		for i, entry := range wList {
			t.Logf("  expected ACE[%d] sid=%s mask=0x%08X flags=0x%02X type=%d", i, entry.sid, entry.mask, entry.flags, entry.typ)
		}
		bail("openClient data-bit access check", start, lastErr)
	}
	defer windows.CloseHandle(pipe)
	sd, gerr := windows.GetSecurityInfo(pipe, windows.SE_KERNEL_OBJECT, ownerInfo)
	if gerr != nil {
		bail("GetSecurityInfo(pipe)", start, gerr)
	}
	owner, protected, list, derr := descriptor(sd)
	if derr != nil {
		bail("descriptor(pipe)", start, derr)
	}
	t.Logf("  pipe SD owner=%s protected=%v aceCount=%d (want owner=SY protected=%v)", owner, protected, len(list), true)
	for i, entry := range list {
		t.Logf("  pipe ACE[%d] sid=%s mask=0x%08X flags=0x%02X type=%d", i, entry.sid, entry.mask, entry.flags, entry.typ)
	}
	if merr := matchDescriptor(sd, pipeACL(d.SID), true); merr != nil {
		t.Logf("  matchDescriptor(pipe, pipeACL) = %v", merr)
	} else {
		t.Logf("  matchDescriptor(pipe, pipeACL) OK")
	}
	ok("openClient", start)

	start = time.Now()
	result, err := clientExchange(pipe, deadline)
	if err != nil {
		t.Errorf("clientExchange: %v (after %v)", err, time.Since(start).Round(time.Millisecond))
	} else {
		t.Logf("  OK  %-20s %v result=0x%08X", "clientExchange", time.Since(start).Round(time.Millisecond), uint32(result))
	}

	// Drain the task instance and report the helper's own exit code.
	if svc != nil {
		drain := time.Now().Add(35 * time.Second)
		for time.Now().Before(drain) {
			group, count, err := svc.instances()
			if err != nil {
				bail("instances(drain)", drain, err)
			}
			group.Release()
			if count == 0 {
				break
			}
			time.Sleep(200 * time.Millisecond)
		}
		if svc.task != nil {
			v, err := oleutil.GetProperty(svc.task, "LastTaskResult")
			if err == nil {
				t.Logf("  task LastTaskResult=0x%08X", uint32(v.Val))
				v.Clear()
			} else {
				var hr *ole.OleError
				t.Logf("  LastTaskResult unavailable: %v", errors.As(err, &hr))
			}
		}
	}
}

// TestPipeACLRoundTrip creates a named pipe with the production pipeACL and
// reopens it with the exact client access mask openClient uses.
//
// The pipe driver adds FILE_READ_ATTRIBUTES (0x80) to the access check of
// every client open, so the client ACE must grant that bit: the legacy
// 0x120003 mask denies the same open even though every requested bit is
// granted. This test pins the current ACL and the legacy denial.
//
// The owner is the current user because an ordinary token cannot claim O:SY;
// the owner does not participate in the client access check and the DACL
// under test is byte-identical to the one the SYSTEM helper applies.
func TestPipeACLRoundTrip(t *testing.T) {
	sid, err := CurrentSID()
	if err != nil {
		t.Fatal(err)
	}
	clientAccess := uint32(windows.READ_CONTROL | windows.SYNCHRONIZE | windows.FILE_READ_DATA | windows.FILE_WRITE_DATA)

	openWith := func(label, sddl string) (windows.Handle, error) {
		t.Helper()
		sa, err := attributes(sddl)
		if err != nil {
			t.Fatalf("%s attributes: %v", label, err)
		}
		name := `\\.\pipe\NativeLauncher.Cache.Regress.` + label
		h, err := windows.CreateNamedPipe(windows.StringToUTF16Ptr(name),
			windows.PIPE_ACCESS_DUPLEX|windows.FILE_FLAG_OVERLAPPED|windows.FILE_FLAG_FIRST_PIPE_INSTANCE,
			windows.PIPE_TYPE_MESSAGE|windows.PIPE_READMODE_MESSAGE|windows.PIPE_REJECT_REMOTE_CLIENTS,
			1, responseSize, requestSize, 0, sa)
		if err != nil {
			t.Fatalf("%s CreateNamedPipe: %v", label, err)
		}
		t.Cleanup(func() { windows.CloseHandle(h) })
		h2, err := windows.CreateFile(windows.StringToUTF16Ptr(name), clientAccess,
			0, nil, windows.OPEN_EXISTING,
			windows.FILE_FLAG_OVERLAPPED|windows.SECURITY_SQOS_PRESENT|windows.SECURITY_IDENTIFICATION, 0)
		if err != nil {
			return h, err
		}
		windows.CloseHandle(h2)
		return h, nil
	}

	// The production ACL with only the owner swapped: the same DACL the
	// SYSTEM helper applies. The client open must succeed and the created
	// pipe must still match the expected descriptor.
	fixed := strings.Replace(pipeACL(sid), "O:SY", "O:"+sid, 1)
	h, err := openWith("fixed", fixed)
	if err != nil {
		t.Errorf("pipeACL client open: %v (accessDenied=%v)", err,
			errors.Is(err, windows.ERROR_ACCESS_DENIED))
	} else {
		sd, serr := windows.GetSecurityInfo(h, windows.SE_KERNEL_OBJECT, ownerInfo)
		if serr != nil {
			t.Errorf("GetSecurityInfo: %v", serr)
		} else if merr := matchDescriptor(sd, fixed, true); merr != nil {
			t.Errorf("matchDescriptor(pipe, pipeACL): %v", merr)
		}
	}

	// Regression: the legacy client ACE (0x120003, missing
	// FILE_READ_ATTRIBUTES) denies the same client open.
	legacy := "O:" + sid + "D:P(A;;FA;;;SY)(A;;0x120003;;;" + sid + ")"
	if _, err := openWith("legacy", legacy); !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		t.Errorf("legacy 0x120003 ACE: want access denied, got %v", err)
	}
}
