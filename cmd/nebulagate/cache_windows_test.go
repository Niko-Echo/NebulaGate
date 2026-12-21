package main

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"native-launcher/internal/cacheauth"

	"golang.org/x/sys/windows"
)

func TestCacheAfterSettingFile(t *testing.T) {
	root := t.TempDir()
	b := backend{script: filepath.Join(root, "backend", "launcher.py")}
	if enabled, err := b.cacheAfterSetting(); enabled || err != nil {
		t.Fatalf("missing setting: %v %v", enabled, err)
	}
	fixtureFile(t, b.stateDir(), "cache-after.json", "true")
	if enabled, err := b.cacheAfterSetting(); !enabled || err != nil {
		t.Fatalf("true setting: %v %v", enabled, err)
	}
	fixtureFile(t, b.stateDir(), "cache-after.json", "\xef\xbb\xbffalse")
	if enabled, err := b.cacheAfterSetting(); enabled || err != nil {
		t.Fatalf("BOM false setting: %v %v", enabled, err)
	}
	fixtureFile(t, b.stateDir(), "cache-after.json", `"on"`)
	if _, err := b.cacheAfterSetting(); err == nil {
		t.Fatal("non-boolean setting was accepted")
	}
}

func TestCacheAfterReportText(t *testing.T) {
	text := cacheReportText(cacheReport{Outcome: "skipped", Reason: "already cleaned after unload"}, nil)
	if !strings.Contains(text, "未执行清理 · 卸载后已清理") || strings.Contains(text, "MiB") {
		t.Fatalf("after-unload skip report: %q", text)
	}
}

func TestAutomaticCacheStderr(t *testing.T) {
	report, detail := splitAutoCacheReport("warning\n" + autoCachePrefix +
		`{"outcome":"skipped","reason":"protected cache authorization is unavailable",` +
		`"available_before_bytes":1048576,"available_after_bytes":2097152,"observed_delta_bytes":1048576}` +
		"\r\nServer stopped before start completed.\n")
	if !strings.Contains(report, "尚无持久授权") ||
		strings.Contains(report, "MiB") || detail != "warning\nServer stopped before start completed." {
		t.Fatalf("report=%q, detail=%q", report, detail)
	}
}

func TestCacheAuthorizationView(t *testing.T) {
	for _, tc := range []struct {
		state          cacheauth.Status
		label, action  string
		statusIncludes string
	}{
		{cacheauth.Status{}, "部署组件", "deploy", "未部署"},
		{cacheauth.Status{Staged: true}, "持久授权", "grant", "组件已部署"},
		{cacheauth.Status{Staged: true, Authorized: true, CanRevoke: true}, "撤销授权", "revoke", "已授权"},
		{cacheauth.Status{Authorized: true, CanRevoke: true}, "撤销授权", "revoke", "已授权"},
		{cacheauth.Status{Authorized: true}, "部署组件", "deploy", "撤销需先部署组件"},
		{cacheauth.Status{Damaged: true, CanRevoke: true}, "撤销授权", "revoke", "损坏或无法验证"},
		{cacheauth.Status{Damaged: true}, "部署组件", "deploy", "损坏或无法验证"},
	} {
		label, status, action := cacheAuthorizationView(tc.state)
		if label != tc.label || action != tc.action || !strings.Contains(status, tc.statusIncludes) {
			t.Errorf("%+v: %q %q %q", tc.state, label, status, action)
		}
	}
}

func TestManualCacheOnlyFallsBackWhenPersistentAuthorizationIsAbsent(t *testing.T) {
	for _, tc := range []struct {
		taskResult         cacheauth.Result
		taskErr, manualErr error
		outcome            string
		manual             bool
	}{
		{cacheauth.Completed, nil, nil, "completed", false},
		{cacheauth.GuardBusy, nil, nil, "skipped", false},
		{cacheauth.TimedOut, nil, nil, "failed", false},
		{cacheauth.Unverified, errors.New("task damaged"), nil, "failed", false},
		{cacheauth.Unverified, cacheauth.ErrUnavailable, nil, "completed", true},
		{cacheauth.Unverified, cacheauth.ErrUnavailable, windows.ERROR_CANCELLED, "cancelled", true},
		{cacheauth.Unverified, cacheauth.ErrUnavailable, cacheauth.ErrManualEntryMissing, "skipped", true},
	} {
		called := false
		report := runManualCache(func() (cacheauth.Result, error) {
			return tc.taskResult, tc.taskErr
		}, func() (cacheauth.Result, error) {
			called = true
			return cacheauth.Completed, tc.manualErr
		})
		if called != tc.manual || report.Outcome != tc.outcome {
			t.Errorf("%+v: called=%v report=%+v", tc, called, report)
		}
	}
}

func TestCacheReportZeroAndMissingMeasurements(t *testing.T) {
	for _, tc := range []struct{ data, expected string }{
		{`{"outcome":"completed","available_before_bytes":0,"available_after_bytes":0,"observed_delta_bytes":0}`, "+0.0 MiB，非清理释放量"},
		{`{"outcome":"partial","available_before_bytes":0,"available_after_bytes":null,"observed_delta_bytes":null}`, "未取得完整"},
	} {
		if result := cacheReportText(decodeCacheReport([]byte(tc.data))); !strings.Contains(result, tc.expected) {
			t.Errorf("result = %q, want %q", result, tc.expected)
		}
	}
}

func TestCacheSampling(t *testing.T) {
	before, after := int64(4<<20), int64(1<<20)
	for _, end := range []*int64{&after, nil} {
		calls := 0
		samples := []*int64{&before, end}
		r := measureCache(func() cacheReport { calls++; return cacheReport{Outcome: "completed"} }, func() *int64 { v := samples[0]; samples = samples[1:]; return v })
		if calls != 1 || len(samples) != 0 || r.Observed <= 0 || r.Before != &before || r.After != end {
			t.Fatal(r)
		}
		if end == nil {
			if r.Delta != nil || !strings.Contains(cacheReportText(r, nil), "缺测") {
				t.Fatal(r)
			}
		} else if r.Delta == nil || *r.Delta != -(3<<20) || !strings.Contains(cacheReportText(r, nil), "-3.0 MiB") {
			t.Fatal(r)
		}
	}
	b := backend{script: filepath.Join(t.TempDir(), "launcher.py")}
	fixtureFile(t, b.stateDir(), "cache-last.json", `{"outcome":"completed","observed_unix":1700000000,"reason":"private","available_before_bytes":0,"available_after_bytes":1048576,"observed_delta_bytes":1048576}`)
	if s := b.lastRAM(); strings.Contains(s, "private") || !strings.Contains(s, "+1.0 MiB") {
		t.Fatal(s)
	}
}
