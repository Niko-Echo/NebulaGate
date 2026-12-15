//go:build windows && amd64

package cacheauth

import (
	"crypto/rand"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestResidentGuardAndStandbyReceipt(t *testing.T) {
	path := filepath.Join(t.TempDir(), guardName)
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	model, helper, other := openGuard(t, path), openGuard(t, path), openGuard(t, path)
	name := `Global\NativeLauncher.Cache.Test.` + rand.Text()
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	release, status := lockBootstrap(name)
	if status != Completed {
		t.Fatal(status)
	}
	defer release()
	done := make(chan Result, 1)
	checkAbsent := func() {
		go func() { done <- withResident(name, windows.Handle(helper), func() Result { return Completed }) }()
		if <-done == Completed {
			t.Fatal("missing shared guard accepted")
		}
	}
	checkAbsent()
	lock, status := lockGuard(model, true)
	if status != Completed {
		t.Fatal(status)
	}
	checkAbsent()
	unlockGuard(model, &lock)
	lock, status = lockGuard(model, false)
	if status != Completed {
		t.Fatal(status)
	}
	defer unlockGuard(model, &lock)
	sid, err := CurrentSID()
	if err != nil {
		t.Fatal(err)
	}
	acl := "O:" + sid + "D:P(A;;FA;;;" + sid + ")"
	for _, tc := range []struct {
		nt   int32
		want Result
	}{{0, Completed}, {-1, Failed}, {1, Failed}} {
		id, err := windows.GenerateGUID()
		if err != nil {
			t.Fatal(err)
		}
		pipe := instancePipe(id)
		deadline := time.Now().Add(3 * time.Second)
		calls, restored := 0, false
		go func() {
			done <- serve(pipe, acl, deadline, func(h windows.Handle) bool { return pipeClientSID(h, sid) }, func(policy uint32, end time.Time, connected func() bool) Result {
				if policy != standbyVersion {
					return InvalidInvocation
				}
				return withResident(name, windows.Handle(helper), func() Result {
					return standbyWithinPermit(end, connected, func() (func(), bool) { return func() { restored = true }, true }, func(class uintptr, p unsafe.Pointer, n uintptr) int32 {
						calls++
						if class != 80 || n != 4 || *(*uint32)(p) != 5 {
							t.Error("unexpected memory operation")
						}
						if _, got := lockGuard(other, true); got != guardBusy {
							t.Error("exclusive lock during standby")
						}
						return tc.nt
					})
				})
			})
		}()
		client, err := openClient(pipe, func(h windows.Handle) error {
			sd, e := windows.GetSecurityInfo(h, windows.SE_KERNEL_OBJECT, ownerInfo)
			if e != nil {
				return e
			}
			return matchDescriptor(sd, acl, true)
		}, deadline)
		if err != nil {
			t.Fatal(err)
		}
		got, err := exchange(client, deadline, standbyVersion)
		windows.CloseHandle(client)
		server := <-done
		if err != nil || got != tc.want || server != got || calls != 1 || !restored {
			t.Fatalf("client %x server %x calls %d restored %t err %v", got, server, calls, restored, err)
		}
		if executePolicy(other, time.Now, nil, nil) != guardBusy {
			t.Fatal("model no longer excludes full cleanup")
		}
	}
}

func TestStandbyPermitLoss(t *testing.T) {
	present := true
	restored := false
	got := standbyWithinPermit(time.Now().Add(time.Second), func() bool { return present }, func() (func(), bool) {
		present = false
		return func() { restored = true }, true
	}, nil)
	if got != TimedOut || !restored {
		t.Fatal("disconnected client retained permit")
	}
	if standbyWithinPermit(time.Now().Add(time.Second), func() bool { return true }, func() (func(), bool) { return nil, false }, nil) != Failed {
		t.Fatal("missing privilege accepted")
	}
}

func executePolicy(guard syscall.Handle, now func() time.Time, enablePrivileges func() (func(), bool),
	setInformation func(class uintptr, payload unsafe.Pointer, size uintptr) int32) result {
	return executeWithinPermit(guard, now, now().Add(5*time.Second), func() bool { return true }, enablePrivileges, setInformation)
}

func openGuard(t *testing.T, path string) syscall.Handle {
	t.Helper()
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	handle, err := syscall.CreateFile(name, syscall.GENERIC_READ, syscall.FILE_SHARE_READ, nil,
		syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { syscall.CloseHandle(handle) })
	return handle
}

func TestPolicyUsingFixtureGuard(t *testing.T) {
	path := filepath.Join(t.TempDir(), "guard.lock")
	if err := os.WriteFile(path, []byte{0}, 0600); err != nil {
		t.Fatal(err)
	}
	cleanup := openGuard(t, path)
	model := openGuard(t, path)
	second := openGuard(t, path)
	offset, status := lockGuard(model, false)
	if status != completed {
		t.Fatal(status)
	}
	blocked := executePolicy(cleanup, time.Now, func() (func(), bool) {
		t.Fatal("privilege requested with the model guard held")
		return nil, false
	}, nil)
	unlockGuard(model, &offset)
	if blocked != guardBusy {
		t.Fatalf("running model did not block cleanup: %v", blocked)
	}
	for _, test := range []struct {
		name     string
		reply    []int32
		expire   bool
		expected result
		calls    int
	}{
		{"all", []int32{0, 0, 0}, false, completed, 3},
		{"some", []int32{0, -1, 0}, false, partial, 3},
		{"none", []int32{-1, -1, -1}, false, failed, 3},
		{"expired", []int32{0}, true, timedOut, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			var calls []uintptr
			var commands []uint32
			restored := false
			now := time.Now()
			outcome := executePolicy(cleanup, func() time.Time { return now }, func() (func(), bool) {
				return func() { restored = true }, true
			}, func(class uintptr, data unsafe.Pointer, size uintptr) int32 {
				if _, s := lockGuard(model, false); s != guardBusy {
					t.Fatal("model guard did not block during cleanup", s)
				}
				if _, s := lockGuard(second, true); s != guardBusy {
					t.Fatal("second cleanup was not excluded", s)
				}
				calls = append(calls, class)
				switch class {
				case systemMemoryListInformation:
					if size != 4 {
						t.Fatal("incorrect memory-list payload length", size)
					}
					commands = append(commands, *(*uint32)(data))
				case systemFileCacheInformation:
					want := fileCacheInfo{minimum: ^uintptr(0), maximum: ^uintptr(0)}
					if size != 64 || *(*fileCacheInfo)(data) != want {
						t.Fatal("incorrect file-cache payload", size)
					}
				default:
					t.Fatal("unexpected region", class)
				}
				if test.expire {
					now = now.Add(6 * time.Second)
				}
				return test.reply[len(calls)-1]
			})
			wantCalls := []uintptr{80, 81, 80}[:test.calls]
			wantCommands := []uint32{2, 5}
			if test.expire {
				wantCommands = wantCommands[:1]
			}
			if outcome != test.expected || !reflect.DeepEqual(calls, wantCalls) ||
				!reflect.DeepEqual(commands, wantCommands) || !restored {
				t.Fatalf("outcome %v, calls %v, commands %v, restored %v", outcome, calls, commands, restored)
			}
			released, status := lockGuard(model, false)
			if status != completed {
				t.Fatal("model guard was not released", status)
			}
			unlockGuard(model, &released)
		})
	}
	if got := executePolicy(syscall.InvalidHandle, time.Now, nil, nil); got != unverified {
		t.Fatal("invalid guard accepted", got)
	}
	if got := executePolicy(cleanup, time.Now, func() (func(), bool) { return nil, false }, nil); got != failed {
		t.Fatal("missing privileges did not fail safely", got)
	}
}
