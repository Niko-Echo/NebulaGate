package main

import (
	"syscall"
	"time"
	"unsafe"
)

type trayState uint8

const (
	trayIdle trayState = iota
	trayReady
	trayYield
	trayFault
	brandIconID       = 101
	firstTrayIconID   = 102
	trayTogglePanelID = 0x7f00
)

var trayLabels = [...]string{"空闲", "模型就绪", "游戏让路", "模型异常"}

func modelTrayState(text, image string, yielding, changing bool) trayState {
	switch {
	case yielding:
		return trayYield
	case !changing && (text == "failed" || text == "unhealthy"):
		return trayFault
	case !changing && text == "ready", image == "ready", image == "generating":
		return trayReady
	default:
		return trayIdle
	}
}

type trayIcon struct {
	checked  time.Time
	values   trayValues
	tip      string
	handle   uintptr
	size     uintptr
	state    trayState
	version4 bool
}

func (s resourceSample) freshSpeed(now time.Time) reading {
	if age := now.Round(0).Sub(s.tokenAt); !s.tokenAt.IsZero() && (age < 0 || age > staleRate) {
		return reading{}
	}
	return s.live
}

type trayValues struct{ vram, live, its reading }

func (m *monitorState) trayValues(now time.Time) trayValues {
	s := &m.sample
	values := trayValues{vram: memoryPercent(s.vram, s.vramTotal), live: s.freshSpeed(now)}
	if !values.live.valid {
		values.its = m.comfy.latest(now)
	}
	return values
}

func (v trayValues) summary(state trayState) string {
	speed := tokenSpeed(v.live)
	if speed == missingSpeed && v.its.valid {
		speed = decimal(v.its, " it/s")
	}
	return title + " · " + trayLabels[state] + " · 显存 " + decimal(v.vram, "%") + " · 实时 " + speed
}

var (
	loadIconImage = user.NewProc("LoadImageW")
	destroyIcon   = user.NewProc("DestroyIcon")
	notifyIcon    = shell.NewProc("Shell_NotifyIconW")
	windowDPI     = user.NewProc("GetDpiForWindow")
	metricForDPI  = user.NewProc("GetSystemMetricsForDpi")
	systemMetric  = user.NewProc("GetSystemMetrics")
	findWindow    = user.NewProc("FindWindowW")
)

func iconSize(metric, dpi uintptr) uintptr {
	if dpi != 0 && metricForDPI.Find() == nil {
		if size, _, _ := metricForDPI.Call(metric, dpi); size != 0 {
			return size
		}
	}
	size, _, _ := systemMetric.Call(metric)
	return size
}

func loadIconResource(instance, resource, size uintptr) uintptr {
	icon, _, _ := loadIconImage.Call(instance, resource, 1, size, size, 0)
	return icon
}

func trayIconSize() uintptr {
	const smCXSmallIcon = 49
	var dpi uintptr
	if taskbar, _, _ := findWindow.Call(str("Shell_TrayWnd"), 0); taskbar != 0 && windowDPI.Find() == nil {
		dpi, _, _ = windowDPI.Call(taskbar)
	}
	return iconSize(smCXSmallIcon, dpi)
}

func (a *application) updateTray() {
	if a.closing || a.destroyed || a.hwnd == 0 {
		return
	}
	var image string
	if a.imageWorker != nil {
		if activity := a.imageWorker.activity.Load(); activity != nil {
			image = activity.phase
		}
	}
	state := modelTrayState(a.model.Phase, image, a.monitor.resourceGameBusy(), a.modelOp != nil || a.forcing)
	now := time.Now()
	old := a.trayIcon
	size := old.size
	if !a.tray || size == 0 || now.Sub(old.checked) >= 5*time.Second {
		size = trayIconSize()
		a.trayIcon.checked = now
	}
	values := a.monitor.trayValues(now)
	if a.tray && old.handle != 0 && size == old.size && state == old.state && values == old.values {
		return
	}
	icon := old.handle
	if icon == 0 || size != old.size || state != old.state {
		icon = loadIconResource(a.instance, uintptr(firstTrayIconID)+uintptr(state), size)
		if icon == 0 {
			return
		}
	}
	tip := values.summary(state)
	if a.tray && icon == old.handle && tip == old.tip {
		a.trayIcon.values = values
		return
	}
	data := trayData{
		hwnd: a.hwnd, id: 1, flags: 1 | 2 | 4 | 0x80, // message, icon, tip, show standard tip in v4
		callback: msgTray, icon: icon,
	}
	data.size = uint32(unsafe.Sizeof(data))
	copy(data.tip[:], syscall.StringToUTF16(tip))
	operation := uintptr(0) // NIM_ADD
	if a.tray {
		operation = 1 // NIM_MODIFY
	}
	ok, _, _ := notifyIcon.Call(operation, pointer(&data))
	if ok == 0 {
		// A lost Explorer registration needs ADD; a DPI-triggered
		// TaskbarCreated can leave the old registration needing MODIFY.
		operation ^= 1
		ok, _, _ = notifyIcon.Call(operation, pointer(&data))
	}
	wasRegistered := a.tray
	a.tray = ok != 0
	if !a.tray {
		if icon != old.handle {
			destroyIcon.Call(icon)
		}
		if wasRegistered && !a.panelShown() {
			bringToFront(a.hwnd)
		}
		return
	}
	version4 := old.version4
	if operation == 0 || !wasRegistered || !old.version4 {
		data.version = 4
		ok, _, _ = notifyIcon.Call(4, pointer(&data)) // NIM_SETVERSION
		version4 = ok != 0
	}
	a.trayIcon = trayIcon{handle: icon, size: size, state: state, version4: version4, tip: tip, values: values, checked: a.trayIcon.checked}
	if old.handle != 0 && icon != old.handle {
		destroyIcon.Call(old.handle)
	}
}

func (a *application) removeTray(hwnd uintptr) {
	data := trayData{hwnd: hwnd, id: 1}
	data.size = uint32(unsafe.Sizeof(data))
	notifyIcon.Call(2, pointer(&data)) // NIM_DELETE
	if a.trayIcon.handle != 0 {
		destroyIcon.Call(a.trayIcon.handle)
	}
	a.tray, a.trayIcon = false, trayIcon{}
}

func (a *application) modelActionsAvailable() bool {
	return !a.busy && !a.closing && !a.forcing
}

func (a *application) canQuickLoad() bool {
	_, picked := a.homeModel()
	return a.modelActionsAvailable() && !modelLive(a.model.Phase) && (picked || a.choices.Source == "")
}

func (a *application) panelShown() bool {
	iconic, _, _ := user.NewProc("IsIconic").Call(a.hwnd)
	return windowVisible(a.hwnd) && iconic == 0
}

func (a *application) trayMenu(p point) {
	if a.closing {
		return
	}
	menu, _, _ := user.NewProc("CreatePopupMenu").Call()
	if menu == 0 {
		return
	}
	defer user.NewProc("DestroyMenu").Call(menu)
	appendMenu := user.NewProc("AppendMenuW")
	add := func(id int, label string, enabled, checked bool) {
		var flags uintptr
		if !enabled {
			flags |= 1 // MF_GRAYED
		}
		if checked {
			flags |= 8 // MF_CHECKED
		}
		appendMenu.Call(menu, flags, uintptr(id), str(label))
	}
	panelLabel := "显示主面板"
	if a.panelShown() {
		panelLabel = "隐藏主面板"
	}
	add(trayTogglePanelID, panelLabel, true, false)
	add(quickLoad, "加载默认模型", a.canQuickLoad(), false)
	label, canUnload := a.unloadAction()
	add(stopModel, label, canUnload, false)
	add(gameSwitch, "游戏自动让路", a.modelActionsAvailable(), a.monitor.config().Mode != gameOff)
	add(copyRemote, "复制 Tailscale 远程地址", a.canCopyRemote(), false)
	appendMenu.Call(menu, 0x800, 0, 0)
	for _, item := range dragRateItems {
		add(int(item.id), item.label, !a.inSizeMove && !a.captionDrag.captured, a.dragRate == item.rate)
	}
	appendMenu.Call(menu, 0x800, 0, 0)
	add(exitApp, "退出 "+title, true, false)

	user.NewProc("SetForegroundWindow").Call(a.hwnd)
	id, _, _ := user.NewProc("TrackPopupMenu").Call(menu, 0x102, uintptr(p.X), uintptr(p.Y), 0, a.hwnd, 0)
	post.Call(a.hwnd, 0, 0, 0)
	if a.closing {
		return
	}
	if id == 0 {
		data := trayData{hwnd: a.hwnd, id: 1}
		data.size = uint32(unsafe.Sizeof(data))
		notifyIcon.Call(3, pointer(&data)) // NIM_SETFOCUS
		return
	}
	for _, item := range dragRateItems {
		if id == uintptr(item.id) {
			if err := a.setDragRate(item.rate); err != nil {
				alert(a.hwnd, "无法保存拖动频率："+err.Error(), 16)
			}
			return
		}
	}
	switch id {
	case trayTogglePanelID:
		if a.tray && a.panelShown() {
			show.Call(a.hwnd, 0)
		} else {
			bringToFront(a.hwnd)
		}
	case quickLoad:
		if a.canQuickLoad() {
			// The existing action uses home controls for missing selections/feedback.
			bringToFront(a.hwnd)
			a.navigate(homePage)
			a.command(quickLoad, 0)
		}
	case stopModel:
		if _, enabled := a.unloadAction(); enabled {
			a.command(stopModel, 0)
		}
	default:
		a.command(int(id), 0)
	}
}

func (a *application) canCopyRemote() bool {
	remote := a.gateway.Remote
	return a.modelActionsAvailable() && remote.Phase == "running" && shareEndpoint.MatchString(remote.URL)
}

func (a *application) trayCallback(wp, lp uintptr) {
	event := lp & 0xffff
	if a.closing {
		return
	}
	if a.trayIcon.version4 {
		if lp>>16&0xffff != 1 {
			return
		}
		switch event {
		case 0x400, 0x401: // NIN_SELECT, NIN_KEYSELECT
			bringToFront(a.hwnd)
		case 0x007b: // WM_CONTEXTMENU, also sent for keyboard invocation
			a.trayMenu(point{X: int32(int16(wp)), Y: int32(int16(wp >> 16))})
		}
		return
	}
	switch event {
	case 0x0202, 0x0203:
		bringToFront(a.hwnd)
	case 0x0205, 0x007b:
		var p point
		user.NewProc("GetCursorPos").Call(pointer(&p))
		a.trayMenu(p)
	}
}
