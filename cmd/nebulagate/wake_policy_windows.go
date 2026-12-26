package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"
)

const wakePolicyFile = "remote-wake-v2.json"
const (
	wakeIdle = 6211 + iota
	wakeManualSwitch
	wakeGameSwitch
	wakeHelp
	wakeTimeoutSwitch
	wakeCooldownSwitch
)

var idleMinutes = []int{0, 1, 5, 10, 15, 30, 60, 120}
var wakeTimeouts = []int{90, 120, 180}
var wakeCooldowns = []int{10, 30, 60}

type wakePolicy struct {
	Schema   int    `json:"schema"`
	Mode     string `json:"mode"`
	Idle     int    `json:"idle_unload_min"`
	Manual   bool   `json:"pause_on_manual_unload"`
	Game     bool   `json:"pause_on_game"`
	Timeout  int    `json:"wake_timeout_sec"`
	Cooldown int    `json:"cooldown_sec"`
}

func defaultWakePolicy() wakePolicy { return wakePolicy{2, "off", 0, true, true, 120, 10} }
func (p wakePolicy) valid() bool {
	return p.Schema == 2 && slices.Contains([]string{"off", "on", "custom"}, p.Mode) && slices.Contains(idleMinutes, p.Idle) && slices.Contains(wakeTimeouts, p.Timeout) && slices.Contains(wakeCooldowns, p.Cooldown)
}
func (p wakePolicy) save(dir string) error {
	if !p.valid() {
		return errors.New("自动唤醒配置无效")
	}
	data, err := json.Marshal(p)
	if err != nil {
		return err
	}
	return atomicWrite(filepath.Join(dir, wakePolicyFile), data)
}
func loadWakePolicy(dir string) (wakePolicy, error) {
	return readWakePolicy(dir, true)
}

func readWakePolicy(dir string, migrate bool) (wakePolicy, error) {
	p := defaultWakePolicy()
	data, err := os.ReadFile(filepath.Join(dir, wakePolicyFile))
	if errors.Is(err, os.ErrNotExist) {
		old, e := os.ReadFile(filepath.Join(dir, wakeFile))
		if errors.Is(e, os.ErrNotExist) {
			return p, nil
		}
		if e != nil {
			return p, e
		}
		switch string(bytes.ToLower(bytes.TrimSpace(old))) {
		case "on":
			p.Mode = "on"
		case "auto":
			p.Mode = "custom"
		}
		if migrate {
			return p, p.save(dir)
		}
		return p, nil
	}
	if err != nil {
		return p, err
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	var fields map[string]json.RawMessage
	if !uniqueJSON(data) || json.Unmarshal(data, &fields) != nil || len(fields) != 7 || d.Decode(&p) != nil || !p.valid() {
		return defaultWakePolicy(), errors.New("自动唤醒配置损坏")
	}
	for _, key := range []string{"schema", "mode", "idle_unload_min", "pause_on_manual_unload", "pause_on_game", "wake_timeout_sec", "cooldown_sec"} {
		if raw := fields[key]; raw == nil || string(raw) == "null" {
			return defaultWakePolicy(), errors.New("自动唤醒配置缺项")
		}
	}
	return p, nil
}
func (w *chatWake) policy() wakePolicy {
	if p := w.settings.Load(); p != nil {
		return *p
	}
	return defaultWakePolicy()
}
func (w *chatWake) apply(p wakePolicy) {
	m := parseWakeMode(p.Mode)
	if m == wakeAuto && p.Manual && w.mode() == wakePaused {
		m = wakePaused
	}
	w.settings.Store(&p)
	w.change(m)
}
func (w *chatWake) limits() (time.Duration, time.Duration) {
	p := w.policy()
	if w.mode() != wakeAuto {
		return wakeLimit, 10 * time.Second
	}
	return time.Duration(p.Timeout) * time.Second, time.Duration(p.Cooldown) * time.Second
}
func (b *wakeBatch) limit() time.Duration {
	if b.timeout > 0 {
		return b.timeout
	}
	return wakeLimit
}
func (a *application) wakeGameBlock() string {
	if a.imageWorker != nil && a.imageWorker.recoveryHeld.Load() {
		return "显存恢复保护"
	}
	c := a.monitor.config()
	if c.Mode == gameOff || !a.monitor.game.Load().busy(time.Now()) {
		return ""
	}
	if c.Mode == gamePerformance {
		return "游戏强制保护"
	}
	if a.wake.mode() != wakeAuto || a.wake.policy().Game {
		return "游戏让路"
	}
	return ""
}
func (a *application) editWake(id int) {
	p := a.wake.policy()
	next := func(values []int, v int) int { return values[(slices.Index(values, v)+1)%len(values)] }
	if id != wakeSwitch && p.Mode != "custom" {
		return
	}
	switch id {
	case wakeSwitch:
		if a.wake.resumeAuto() {
			a.text(footer, "已恢复自动唤醒")
			a.updateButtons()
			return
		}
		p.Mode = map[string]string{"off": "custom", "custom": "on", "on": "off"}[p.Mode]
	case wakeIdle:
		i := listIndex(a.controls[wakeIdle].handle, 0x147)
		if i < 0 || i >= len(idleMinutes) {
			return
		}
		p.Idle = idleMinutes[i]
	case wakeManualSwitch:
		p.Manual = !p.Manual
	case wakeGameSwitch:
		p.Game = !p.Game
	case wakeTimeoutSwitch:
		p.Timeout = next(wakeTimeouts, p.Timeout)
	case wakeCooldownSwitch:
		p.Cooldown = next(wakeCooldowns, p.Cooldown)
	case wakeHelp:
		alert(a.hwnd, "自定义自动唤醒\n空闲从文字模型就绪或最后一个任务结束计时，永不为默认。只请求正常卸载，保留网关和共享。\n手动暂停后点击档位、手动加载成功或重启恢复。\n关闭游戏暂停仅允许均衡共存；性能让路和强制保护仍优先。\n超时限制首问等待，冷却限制失败后的再次尝试。", 0x40)
		return
	default:
		return
	}
	if p.save(a.backend.stateDir()) != nil {
		a.text(footer, "自动唤醒设置保存失败")
		a.syncWakeSettings()
		return
	}
	a.wake.apply(p)
	slots.activity.touch()
	a.text(footer, "自动唤醒："+a.wake.mode().title()+" · 自定义选项仅在自定义档生效")
	a.updateButtons()
}
func (a *application) syncWakeSettings() {
	p := a.wake.policy()
	enabled := p.Mode == "custom" && a.modelActionsAvailable() && !a.confirming
	for id := wakeIdle; id <= wakeCooldownSwitch; id++ {
		a.enabled(id, enabled)
	}
	a.textIfChanged(wakeManualSwitch, "手动卸载暂停："+onOff(p.Manual))
	a.textIfChanged(wakeGameSwitch, "游戏暂停："+onOff(p.Game))
	a.textIfChanged(wakeTimeoutSwitch, fmt.Sprintf("超时 %ds", p.Timeout))
	a.textIfChanged(wakeCooldownSwitch, fmt.Sprintf("冷却 %ds", p.Cooldown))
	h := a.controls[wakeIdle].handle
	if i := slices.Index(idleMinutes, p.Idle); i != listIndex(h, 0x147) {
		send.Call(h, 0x14e, uintptr(i), 0)
	}
}
