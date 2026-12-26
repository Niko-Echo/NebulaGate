package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"native-launcher/internal/cacheauth"

	"golang.org/x/sys/windows"
)

type cacheReport struct {
	Observed int64  `json:"observed_unix,omitempty"`
	Outcome  string `json:"outcome"`
	Reason   string `json:"reason"`
	Before   *int64 `json:"available_before_bytes"`
	After    *int64 `json:"available_after_bytes"`
	Delta    *int64 `json:"observed_delta_bytes"`
}

func availableRAM() *int64 {
	total, available := physicalMemory()
	if total == 0 {
		return nil
	}
	n := int64(available)
	return &n
}

func measureCache(run func() cacheReport, sample func() *int64) cacheReport {
	before := sample()
	r := run()
	after := sample()
	r.Observed = time.Now().Unix()
	if r.Outcome == "completed" || r.Outcome == "partial" {
		r.Before, r.After, r.Delta = before, after, nil
		if before != nil && after != nil {
			d := *after - *before
			r.Delta = &d
		}
	}
	return r
}

func (b backend) lastRAM() string {
	var r cacheReport
	if readJSON(filepath.Join(b.stateDir(), "cache-last.json"), &r) != nil || r.Observed <= 0 || (r.Outcome != "completed" && r.Outcome != "partial") {
		return ""
	}
	r.Reason = ""
	return time.Unix(r.Observed, 0).Format("01-02 ") + cacheReportText(r, nil)
}

func decodeCacheReport(output []byte) (cacheReport, error) {
	var report cacheReport
	if err := json.Unmarshal(output, &report); err != nil {
		return cacheReport{}, fmt.Errorf("无法读取清理结果")
	}
	switch report.Outcome {
	case "completed", "partial", "failed", "skipped", "cancelled":
	default:
		return cacheReport{}, fmt.Errorf("桥接返回了未知的清理状态")
	}
	return report, nil
}

func protectedCache(run func() (cacheauth.Result, error)) cacheReport {
	return measureCache(func() cacheReport {
		outcome, reason := cacheauth.ResultReport(run())
		return cacheReport{Outcome: outcome, Reason: reason}
	}, availableRAM)
}
func runManualCache(run, manual func() (cacheauth.Result, error)) cacheReport {
	return measureCache(func() (report cacheReport) {
		result, err := run()
		if errors.Is(err, cacheauth.ErrUnavailable) {
			result, err = manual()
			report.Outcome, report.Reason = cacheauth.ManualReport(result, err)
			return report
		}
		report.Outcome, report.Reason = cacheauth.ResultReport(result, err)
		return report
	}, availableRAM)
}

func (b backend) cacheAutoSetting() (bool, error) {
	data, err := os.ReadFile(filepath.Join(b.stateDir(), "cache-auto.json"))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	// The bridge reads UTF-8 with an optional BOM and requires a JSON boolean.
	var enabled *bool
	if json.Unmarshal(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf")), &enabled) != nil || enabled == nil {
		return false, fmt.Errorf("自动清理设置无效")
	}
	return *enabled, nil
}

func (b backend) setCacheAuto(enabled bool) error {
	return b.saveCachePreference("cache-auto.json", enabled, b.cacheAutoSetting)
}

func (b backend) cacheAfterSetting() (bool, error) {
	data, err := os.ReadFile(filepath.Join(b.stateDir(), "cache-after.json"))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	// The bridge reads UTF-8 with an optional BOM and requires a JSON boolean.
	var enabled *bool
	if json.Unmarshal(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf")), &enabled) != nil || enabled == nil {
		return false, fmt.Errorf("卸载后清理设置无效")
	}
	return *enabled, nil
}

func (b backend) setCacheAfter(enabled bool) error {
	return b.saveCachePreference("cache-after.json", enabled, b.cacheAfterSetting)
}

// Only persist the preference. Authorization and cleanup stay with cacheauth.
// Use the same first-byte exclusive lock and timeout as launcher.control_lock.
func (b backend) saveCachePreference(name string, enabled bool, read func() (bool, error)) error {
	dir := b.stateDir()
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		lock, err := tryStateLock(filepath.Join(dir, "control.lock"), true)
		if err != nil {
			return err
		}
		if lock != nil {
			defer lock.Close()
			data, _ := json.Marshal(enabled)
			if err := atomicWrite(filepath.Join(dir, name), data); err != nil {
				return err
			}
			got, err := read()
			if err != nil {
				return err
			}
			if got != enabled {
				return errors.New("清理设置未能保存")
			}
			return nil
		}
		if time.Now().After(deadline) {
			return errors.New("启动器正忙，请稍后重试")
		}
		time.Sleep(25 * time.Millisecond)
	}
}

const autoCachePrefix = "Automatic Windows memory cleanup: "

func (b backend) activeCacheReport() (run, text string) {
	run, err := b.activeRun()
	if err != nil || run == "" {
		return "", ""
	}
	data, err := os.ReadFile(filepath.Join(run, "cache-cleanup.json"))
	if err != nil {
		return "", ""
	}
	return run, cacheReportText(decodeCacheReport(data))
}

// activeCacheAfterReport reads the after-unload cleanup report the supervisor
// wrote for the active run. The report only exists once a supervised unload
// completed with the after-unload setting on.
func (b backend) activeCacheAfterReport() (run, text string) {
	run, err := b.activeRun()
	if err != nil || run == "" {
		return "", ""
	}
	data, err := os.ReadFile(filepath.Join(run, "cache-after.json"))
	if err != nil {
		return "", ""
	}
	return run, cacheReportText(decodeCacheReport(data))
}

func splitAutoCacheReport(stderr string) (report string, detail string) {
	var other []string
	for _, line := range strings.Split(strings.TrimSpace(stderr), "\n") {
		if payload, ok := strings.CutPrefix(line, autoCachePrefix); ok {
			result, err := decodeCacheReport([]byte(payload))
			report = cacheReportText(result, err)
		} else {
			other = append(other, line)
		}
	}
	return report, strings.TrimSpace(strings.Join(other, "\n"))
}

func cacheReportText(report cacheReport, err error) string {
	if err != nil {
		return "无法确认清理结果 · " + err.Error()
	}
	status := map[string]string{
		"completed": "内存清理完成", "partial": "部分清理完成", "failed": "清理失败",
		"skipped": "未执行清理", "cancelled": "已取消清理",
	}[report.Outcome]
	if report.Observed > 0 {
		status = time.Unix(report.Observed, 0).Format("15:04:05") + " · " + status
	}
	reason := map[string]string{
		"an owned model is active or starting":                      "托管模型正在运行或启动",
		"another cache operation is in progress":                    "另一项缓存操作正在进行",
		"UAC was declined":                                          "未同意 Windows 管理员权限请求",
		"UAC approval or elevated launch timed out":                 "等待管理员确认或启动超时",
		"elevated cleanup did not finish in time":                   "管理员清理未及时返回，无法确认完成",
		"required cleanup privileges unavailable without elevation": "缺少清理权限",
		"protected cache authorization is unavailable":              "尚无持久授权",
		"protected cache authorization could not be verified":       "持久授权损坏或无法验证",
		"trusted one-time cleanup entry is not installed":           "缺少单次清理入口，请通过受信任的产品安装修复",
		"one-time administrator operation could not be verified":    "无法验证本次管理员清理",
		"automatic cleanup is turned off":                           "加载前清理已关闭",
		"model stop requested":                                      "已请求停止模型",
		"already cleaned after unload":                              "卸载后已清理",
		"some regions or volumes did not complete":                  "部分区域或卷未完成",
		"see region results":                                        "缓存区域操作失败",
		"no supported region completed":                             "没有完成任何受支持的缓存区域操作",
	}[report.Reason]
	if detail, ok := strings.CutPrefix(report.Reason, "protected cache authorization could not be verified: "); ok {
		reason = "持久授权损坏或无法验证 · " + detail
	} else if detail, ok := strings.CutPrefix(report.Reason, "one-time administrator operation could not be verified: "); ok {
		reason = "无法验证本次管理员清理 · " + detail
	} else if reason == "" {
		reason = report.Reason
	}
	if reason != "" {
		status += " · " + reason
	}
	if report.Outcome != "completed" && report.Outcome != "partial" {
		return status
	}
	if report.Before != nil && report.After != nil && report.Delta != nil {
		mib := float64(1 << 20)
		status += fmt.Sprintf("\n系统可用 RAM %.1f → %.1f MiB（%+.1f MiB，非清理释放量）",
			float64(*report.Before)/mib, float64(*report.After)/mib, float64(*report.Delta)/mib)
	} else {
		value := func(p *int64) string {
			if p == nil {
				return "缺测"
			}
			return fmt.Sprintf("%.1f MiB", float64(*p)/(1<<20))
		}
		status += "\n系统可用 RAM " + value(report.Before) + " → " + value(report.After) + " · 未取得完整读数"
	}
	return status
}

func (a *application) refreshCacheSetting() {
	a.cacheAuto, a.cacheSettingErr = a.backend.cacheAutoSetting()
	a.cacheAfter, a.cacheAfterErr = a.backend.cacheAfterSetting()
	label, status, action := cacheAuthorizationView(cacheauth.Inspect())
	if action == "grant" {
		label = "请求授权"
	}
	a.cacheAction = action
	a.text(cacheAdminButton, label)
	a.text(234, status)
	a.renderCacheSetting()
	a.renderCacheAfterSetting()
	a.updateButtons()
}

func cacheAuthorizationView(state cacheauth.Status) (label, status, action string) {
	switch {
	case state.Damaged && state.CanRevoke:
		return "撤销授权", "持久授权损坏或无法验证；请由管理员检查。", "revoke"
	case state.Damaged:
		return "部署组件", "持久授权损坏或无法验证；需管理员组件。", "deploy"
	case state.Authorized && state.CanRevoke:
		return "撤销授权", "按需任务已授权。", "revoke"
	case state.Authorized:
		return "部署组件", "按需任务已授权；撤销需先部署组件。", "deploy"
	case state.Staged:
		return "持久授权", "组件已部署；未授权时手动清理需单次 UAC。", "grant"
	default:
		return "部署组件", "未部署持久授权组件。", "deploy"
	}
}

func cacheDeploymentText(err error) string {
	switch {
	case err == nil:
		return "组件部署完成 · 本次未注册任务。"
	case errors.Is(err, windows.ERROR_CANCELLED):
		return "部署已取消 · 未同意 Windows 管理员权限请求。"
	case errors.Is(err, os.ErrDeadlineExceeded):
		return "部署超时 · 未及时取得 Windows 确认或部署结果。"
	case errors.Is(err, cacheauth.ErrProvisionEntryMissing):
		return "缺少受保护的部署入口 · 请通过可信渠道升级产品安装。"
	default:
		return "组件部署失败 · " + err.Error()
	}
}

func (a *application) changeCacheAuthorization() {
	action := a.cacheAction
	if a.busy || a.closing || action == "" {
		return
	}
	hwnd := a.hwnd
	pending := "等待管理员确认缓存授权…"
	if action == "deploy" {
		pending = "正在部署组件 · 等待 Windows 管理员确认…"
		a.text(cacheStatus, pending)
	}
	a.work(pending, func() (string, error) {
		if !slots.owner.TryLock() {
			return "", errors.New("后台任务正在运行，请稍后再清理")
		}
		defer slots.owner.Unlock()
		if action == "deploy" {
			text := cacheDeploymentText(cacheauth.RequestDeployment(hwnd))
			a.queue(func() {
				if !a.closing {
					a.refreshCacheSetting()
					a.text(cacheStatus, text)
				}
			})
			return "就绪", nil
		}
		err := cacheauth.RequestAdmin(hwnd, action)
		text := "已部署持久缓存授权"
		if action == "revoke" {
			text = "已撤销持久缓存授权"
		}
		if errors.Is(err, windows.ERROR_CANCELLED) {
			text = "管理员确认已取消"
		} else if err != nil {
			text = "缓存授权操作未完成 · " + err.Error()
		}
		a.queue(func() {
			a.refreshCacheSetting()
			a.text(cacheStatus, text)
		})
		return "就绪", nil
	})
}

func serveCacheClient() {
	if err := json.NewEncoder(os.Stdout).Encode(protectedCache(cacheauth.Run)); err != nil {
		os.Exit(1)
	}
}

func (a *application) renderCacheSetting() {
	switch {
	case a.cacheSettingErr != nil:
		a.text(cacheToggle, "加载前清理：未知")
	case a.cacheAuto:
		a.text(cacheToggle, "加载前清理：开")
	default:
		a.text(cacheToggle, "加载前清理：关")
	}
}

func (a *application) toggleCacheSetting() {
	next := a.cacheSettingErr == nil && !a.cacheAuto
	a.work("正在保存自动清理设置…", func() (string, error) {
		err := a.backend.setCacheAuto(next)
		a.queue(func() {
			a.refreshCacheSetting()
			if err != nil {
				a.text(cacheStatus, "无法保存自动清理设置 · "+err.Error())
			} else {
				a.text(cacheStatus, "已保存 · 开关不授予权限；持久授权不可用时会跳过。")
			}
		})
		if err != nil {
			return "自动清理设置未确认保存", nil
		}
		return "已保存自动清理设置", nil
	})
}

func (a *application) renderCacheAfterSetting() {
	switch {
	case a.cacheAfterErr != nil:
		a.text(cacheAfterToggle, "卸载后清理：未知")
	case a.cacheAfter:
		a.text(cacheAfterToggle, "卸载后清理：开")
	default:
		a.text(cacheAfterToggle, "卸载后清理：关")
	}
}

func (a *application) toggleCacheAfterSetting() {
	next := a.cacheAfterErr == nil && !a.cacheAfter
	a.work("正在保存卸载后清理设置…", func() (string, error) {
		err := a.backend.setCacheAfter(next)
		a.queue(func() {
			a.refreshCacheSetting()
			if err != nil {
				a.text(cacheStatus, "无法保存卸载后清理设置 · "+err.Error())
			} else {
				a.text(cacheStatus, "已保存 · 卸载后清理由监督进程执行；持久授权不可用时会跳过。")
			}
		})
		if err != nil {
			return "卸载后清理设置未确认保存", nil
		}
		return "已保存卸载后清理设置", nil
	})
}

func (a *application) showCacheReport(text string) {
	a.text(cacheStatus, text)
	a.text(homeCacheStatus, text)
}

func (a *application) cleanCache() {
	if a.busy || a.closing {
		return
	}
	const pending = "正在检查内存清理条件…"
	a.showCacheReport(pending)
	hwnd := a.hwnd
	a.work(pending, func() (string, error) {
		report := runManualCache(cacheauth.Run, func() (cacheauth.Result, error) {
			return cacheauth.RequestManual(hwnd)
		})
		if report.Outcome == "completed" || report.Outcome == "partial" {
			safe := report
			safe.Reason = ""
			if data, err := json.Marshal(safe); err == nil {
				_ = atomicWrite(filepath.Join(a.backend.stateDir(), "cache-last.json"), data)
			}
		}
		a.queue(func() {
			a.showCacheReport(cacheReportText(report, nil))
			if a.page == settingsPage && !a.closing {
				a.refreshCacheSetting()
			}
		})
		return "就绪", nil
	})
}
