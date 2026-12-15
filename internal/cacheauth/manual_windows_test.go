package cacheauth

import (
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestManualPermit(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  time.Duration
	}{
		{"11000", time.Second},
		{"70000", approvalBudget},
		{"70001", 0},
		{"10000", 0},
		{"9999", 0},
		{"011000", 0},
		{"+11000", 0},
		{"11000 command", 0},
		{"18446744073709551616", 0},
	} {
		if got := permitRemaining(tc.value, 10000); got != tc.want {
			t.Errorf("%q: got %v want %v", tc.value, got, tc.want)
		}
	}
}

func TestManualApprovalReportsCancellationAndLateLaunch(t *testing.T) {
	handle, err := awaitLaunch(time.Second, func() (windows.Handle, error) {
		return 0, windows.ERROR_CANCELLED
	}, func(windows.Handle) {})
	if outcome, _ := ManualReport(Unverified, err); handle != 0 || outcome != "cancelled" {
		t.Fatalf("handle=%v, err=%v, outcome=%q", handle, err, outcome)
	}
	proceed := make(chan struct{})
	closed := make(chan windows.Handle, 1)
	handle, err = awaitLaunch(time.Millisecond, func() (windows.Handle, error) {
		<-proceed
		return 123, nil
	}, func(h windows.Handle) { closed <- h })
	close(proceed)
	if !errors.Is(err, errApprovalTimeout) || handle != 0 {
		t.Fatalf("late approval did not time out: %v, %v", handle, err)
	}
	select {
	case got := <-closed:
		if got != 123 {
			t.Fatal(got)
		}
	case <-time.After(time.Second):
		t.Fatal("late process handle was not closed")
	}
	if _, cause := ManualReport(Unverified, err); cause != "UAC approval or elevated launch timed out" {
		t.Fatal(cause)
	}
	if _, cause := ManualReport(approvalExpired, nil); cause != "UAC approval or elevated launch timed out" {
		t.Fatal(cause)
	}
	if _, cause := ManualReport(Unverified, os.ErrDeadlineExceeded); cause != "elevated cleanup did not finish in time" {
		t.Fatal(cause)
	}
}

func TestManualBootstrapMutexExcludesOtherThreadsBeforeDeployment(t *testing.T) {
	name := `Global\NativeLauncher.Cache.Test.` + rand.Text()
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	release, status := lockBootstrap(name)
	if status != Completed {
		t.Fatal(status)
	}
	defer release()
	result := make(chan Result, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		unlock, got := lockBootstrap(name)
		if unlock != nil {
			unlock()
		}
		result <- got
	}()
	if got := <-result; got != GuardBusy {
		t.Fatal(got)
	}
}

func TestAuthorizationMissingVersusOrphanedAndUntrusted(t *testing.T) {
	s := &systemPath{root: filepath.Join(t.TempDir(), rootName)}
	defer s.close()
	manager := &revokeScheduler{}
	_, _, err := readAuthorization(s, testSID, manager)
	if !errors.Is(err, ErrUnavailable) {
		t.Fatal(err)
	}
	manager.folder = true
	_, _, err = readAuthorization(s, testSID, manager)
	if err == nil || errors.Is(err, ErrUnavailable) {
		t.Fatalf("orphaned folder allowed fallback: %v", err)
	}
	manager.folder = false
	if err := os.Mkdir(s.root, 0700); err != nil {
		t.Fatal(err)
	}
	_, _, err = readAuthorization(s, testSID, manager)
	if err == nil || errors.Is(err, ErrUnavailable) {
		t.Fatalf("untrusted directory allowed fallback: %v", err)
	}
}

func TestStagingRejectsUntrustedDirectory(t *testing.T) {
	s := &systemPath{windows: t.TempDir()}
	defer s.close()
	parent := filepath.Join(s.windows, adminName)
	if err := os.Mkdir(parent, 0700); err != nil {
		t.Fatal(err)
	}
	if err := stage(s, manualEntry, []byte("fixture"), nil); err == nil {
		t.Fatal("staged in an untrusted directory")
	}
	if files, err := os.ReadDir(parent); err != nil || len(files) != 0 {
		t.Fatalf("staging touched the rejected directory: %v %v", files, err)
	}
}

func TestFixedEntriesRefuseOrdinaryToken(t *testing.T) {
	if windows.GetCurrentProcessToken().IsElevated() {
		t.Skip("only exercise refusal with an ordinary token")
	}
	if err := Stage([]byte("fixture")); err == nil {
		t.Fatal("ordinary token was allowed to stage")
	}
	if err := StageManual([]byte("fixture")); err == nil {
		t.Fatal("ordinary token was allowed to install the one-time entry")
	}
	if err := StageProduct([]byte("manual"), []byte("provision")); err == nil {
		t.Fatal("ordinary token was allowed to install product entries")
	}
	permit := strconv.FormatUint(ticks()+10000, 10)
	if err := ServeDeployment(permit, []byte("fixture")); err == nil {
		t.Fatal("ordinary token was allowed to publish the persistent component")
	}
	if got := ServeManual(permit); got != Unverified {
		t.Fatalf("manual entry accepted ordinary token: %v", got)
	}
	if got := ServeOneTime(permit); got != Unverified {
		t.Fatalf("one-time entry accepted ordinary token: %v", got)
	}
	if got := ServeInstalled(); got != InvalidInvocation {
		t.Fatalf("task entry accepted ordinary token: %v", got)
	}
}

func TestTrustedManualEntrySelection(t *testing.T) {
	invalid := errors.New("invalid protected path")
	for _, tc := range []struct {
		manualErr, legacyErr error
		wantErr              error
		wantNames            []string
	}{
		{nil, nil, nil, []string{manualEntry}},
		{os.ErrNotExist, nil, nil, []string{manualEntry, deployer}},
		{os.ErrNotExist, os.ErrNotExist, ErrManualEntryMissing, []string{manualEntry, deployer}},
		{invalid, nil, invalid, []string{manualEntry}},
		{os.ErrNotExist, invalid, invalid, []string{manualEntry, deployer}},
	} {
		var names []string
		_, err := trustedManualEntry(&systemPath{}, func(_ *systemPath, name string) (*os.File, error) {
			names = append(names, name)
			if name == manualEntry {
				return nil, tc.manualErr
			}
			return nil, tc.legacyErr
		})
		if !errors.Is(err, tc.wantErr) || !slices.Equal(names, tc.wantNames) {
			t.Errorf("got %v, %v; want %v, %v", names, err, tc.wantNames, tc.wantErr)
		}
	}
}
