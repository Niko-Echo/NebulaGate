package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/sys/windows/registry"
)

const startupKey = `Software\Microsoft\Windows\CurrentVersion\Run`
const startupValue = "NativeLauncherPreview"

// Never claim a Run entry belonging to another copy of the launcher.
func startupState(toggle bool) (bool, error) {
	exe, err := os.Executable()
	if err != nil {
		return false, err
	}
	command := `"` + exe + `"`
	var k registry.Key
	if toggle {
		k, _, err = registry.CreateKey(registry.CURRENT_USER, startupKey, registry.QUERY_VALUE|registry.SET_VALUE)
	} else {
		k, err = registry.OpenKey(registry.CURRENT_USER, startupKey, registry.QUERY_VALUE)
		if errors.Is(err, registry.ErrNotExist) {
			return false, nil
		}
	}
	if err != nil {
		return false, err
	}
	defer k.Close()
	value, _, err := k.GetStringValue(startupValue)
	if errors.Is(err, registry.ErrNotExist) {
		if !toggle {
			return false, nil
		}
		if len(command) > 260 {
			return false, fmt.Errorf("启动路径过长")
		}
		return true, k.SetStringValue(startupValue, command)
	}
	if err != nil {
		return false, err
	}
	if !strings.EqualFold(value, command) {
		return false, fmt.Errorf("其他版本已注册开机启动")
	}
	if toggle {
		return false, k.DeleteValue(startupValue)
	}
	return true, nil
}
func onOff(on bool) string {
	if on {
		return "开"
	}
	return "关"
}
func rules(list string) []string {
	entries := strings.FieldsFunc(list, func(r rune) bool { return strings.ContainsRune(";,，；\n", r) })
	for i, s := range entries {
		entries[i] = strings.TrimSpace(s)
	}
	return slices.DeleteFunc(entries, func(s string) bool { return s == "" })
}
func (c *gameConfig) addGame(path string) error {
	name := filepath.Base(path)
	if !strings.EqualFold(filepath.Ext(name), ".exe") || len(name) <= 4 || strings.ContainsAny(name, ";,，；\r\n") {
		return fmt.Errorf("请选择名称中不含列表分隔符的 .exe 文件")
	}
	if listed(c.Exclude, name) {
		return fmt.Errorf("该进程已被排除，请先在游戏监测中调整")
	}
	if listed(c.Include, name) {
		return fmt.Errorf("此进程已在列表中")
	}
	c.Include = strings.Join(append(rules(c.Include), name), ";")
	return nil
}
func (a *application) renderSoftware() {
	c := a.monitor.config()
	a.text(gameSwitch, "联动："+onOff(c.Mode != gameOff))
	policy := fmt.Sprintf("卸载并延时恢复 · 冷却 %d 秒", c.Cooldown)
	if c.Mode == gameBalanced {
		policy = "沿用监控设置 · 弹性显存"
	}
	if c.Mode == gameOff {
		policy = "联动已关闭 · 开启时恢复上次模式"
	}
	a.text(ruleStatus, policy)
	h := a.controls[ruleList].handle
	send.Call(h, 0x14b, 0, 0)
	items := rules(c.Include)
	if len(items) == 0 {
		send.Call(h, 0x143, 0, str("未添加 · 使用自动检测"))
	}
	for _, name := range items {
		send.Call(h, 0x143, 0, str(strings.ReplaceAll(name, "\x00", "")))
	}
	send.Call(h, 0x14e, 0, 0)
	a.enabled(removeRule, len(items) > 0)
	a.text(gameHUD, "游戏时隐藏 HUD："+onOff(c.HideHUDInGame))
	a.text(minimizeTray, "最小化到托盘："+onOff(c.MinimizeTray))
	a.startupAvailable = false
	if a.startup != nil {
		on, err := a.startup(false)
		a.startupAvailable = err == nil
		a.text(loginStart, "开机自启："+onOff(on))
	}
	if !a.startupAvailable {
		a.text(loginStart, "自启不可用")
	}
	a.enabled(loginStart, a.startupAvailable)
}

func (a *application) syncSoftware(available, prompt bool) {
	if a.page != settingsPage {
		return
	}
	for _, id := range []int{gameSwitch, addRule, gameHUD, minimizeTray, openLogs} {
		a.enabled(id, available)
	}
	a.enabled(removeRule, available && len(rules(a.monitor.config().Include)) != 0)
	a.enabled(loginStart, available && a.startupAvailable)
	i := a.gatewayIntent
	a.textIfChanged(autoShare, "模型就绪后自动共享："+onOff(i.Share))
	a.enabled(autoShare, available && a.canToggleSharing())
	status := phaseLabel(a.gateway.Remote.Phase)
	switch {
	case !i.Share:
		status = "共享已关 · 未检查授权"
	case !i.Running:
		status = "网关已停止 · 手动启动后生效"
	case prompt:
		status = "等待浏览器授权"
	case a.gateway.Remote.Phase == "running":
		status = "已授权 · 共享中"
	}
	a.textIfChanged(authStatus, status)
	label := "重新授权"
	if prompt {
		label = "在浏览器中授权"
	}
	a.textIfChanged(reauthorize, label)
	a.enabled(reauthorize, available && a.child != nil && i.Share && i.Running && (prompt || a.gateway.Remote.Phase == "running" || a.gateway.Remote.Phase == "failed"))
}

func (a *application) softwareCommand(id int) bool {
	c := a.monitor.config()
	switch id {
	case gameSwitch:
		c.toggleGameMode()
	case addRule:
		path, err := pickFile(a.hwnd, "选择游戏进程", "*.exe")
		if path == "" && err == nil {
			return true
		}
		if err == nil {
			err = c.addGame(path)
		}
		if err != nil {
			a.detail(err.Error(), true)
			return true
		}
	case removeRule:
		entries := rules(c.Include)
		i := listIndex(a.controls[ruleList].handle, comboGetSelection)
		if i < 0 || i >= len(entries) {
			return true
		}
		c.Include = strings.Join(slices.Delete(entries, i, i+1), ";")
	case gameHUD:
		c.HideHUDInGame = !c.HideHUDInGame
	case minimizeTray:
		c.MinimizeTray = !c.MinimizeTray
	case loginStart:
		if !a.startupAvailable {
			return true
		}
		if _, err := a.startup(true); err != nil {
			a.detail(err.Error(), true)
		}
		a.renderSoftware()
		return true
	case openLogs:
		dir, err := a.backend.activeRun()
		if err != nil || dir == "" || !regular(filepath.Join(dir, "engine.log")) {
			dir = a.backend.stateDir()
			if err := os.MkdirAll(dir, 0700); err != nil {
				a.detail(err.Error(), true)
				return true
			}
			a.detail("各次运行的 engine.log 位于对应运行目录内", false)
		}
		if openURL(a.hwnd, dir) != nil {
			a.detail("无法打开日志目录", true)
		}
		return true
	case autoShare:
		a.toggleSharing()
		return true
	case reauthorize:
		if a.child == nil || !a.gatewayIntent.Running || !a.gatewayIntent.Share {
			return true
		}
		if loginURL.MatchString(a.child.authorization()) {
			a.command(authorize, 0)
			return true
		}
		if alert(a.hwnd, "重新启动本机网关并请求 Tailscale 重新授权？现有连接将中断。", 4|32|256) == 6 {
			a.changeGatewayIntent(a.gatewayIntent, gatewayPort)
		}
		return true
	default:
		return false
	}
	if a.saveMonitor(c) {
		if a.page == settingsPage {
			a.renderSoftware()
		}
		if a.page == gamePage && id == gameSwitch {
			send.Call(a.controls[gameMode].handle, 0x14e, uintptr(c.Mode), 0)
		}
		a.detail("设置已保存", false)
	}
	return true
}
