package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/sys/windows/registry"
)

const (
	hardwareToggle    = 470
	detailGraph       = 400
	detailLabel       = 410
	perfLive          = 418
	perfHistory       = 419
	gameField         = 430
	overlayGameToggle = 489
	detailCardWidth   = 271
)
const (
	perfBack = 450 + iota
	perfGame
	overlayToggle
	overlayPosition
	cpuInfo
	gpuInfo
	weightInfo
	gameInfo
	gameBack
	gameMode
	gameSave
	gameStatus
	stripOpen
	stripBack
	stripChoice
)
const (
	gameOff = iota
	gameBalanced
	gamePerformance
)

type gameConfig struct {
	Mode, Percent, MiB, Sustain, Cooldown int
	DedicatedMiB                          int
	Include, Exclude                      string
}
type monitorConfig struct {
	gameConfig
	LastGameMode                           int `json:",omitempty"`
	MinimizeTray                           bool
	Overlay, HideHUDInGame                 bool
	Position                               int
	GraphWidth, GraphSeconds, RangeSeconds int
	Detail, FontSize, Opacity              int
}

func (c *monitorConfig) toggleGameMode() {
	if c.Mode != gameOff {
		c.LastGameMode, c.Mode = c.Mode, gameOff
	} else if c.LastGameMode == gameBalanced {
		c.Mode = gameBalanced
	} else {
		c.Mode = gamePerformance
	}
}

type monitorState struct {
	settings    atomic.Pointer[monitorConfig]
	status      atomic.Pointer[string]
	game        atomic.Pointer[gameDetection]
	overlay     uintptr
	painted     time.Time
	paintConfig monitorConfig
	paintArea   rect
	paintDPI    uintptr
	paintCells  []stripCell
	hadTrace    bool
	sample      resourceSample
	text        textTrace
	comfy       samplingTrace
}

type stripOption struct {
	label  string
	names  []string
	values []int
}

var stripOptions = []stripOption{
	{"显示内容", []string{"文字速度", "文字均速与极值 + 绘图速度", "双速度 + 曲线", "双速度 + 曲线 + CPU / GPU", "全部（含显存、温度、内存、读写）"}, []int{0, 1, 2, 3, 4}},
	{"曲线宽度", []string{"短 · 80 px", "中 · 140 px", "长 · 220 px"}, []int{80, 140, 220}},
	{"曲线时长", []string{"10 秒", "30 秒", "60 秒"}, []int{10, 30, 60}},
	{"最低 / 最高窗口", []string{"5 秒", "10 秒"}, []int{5, 10}},
	{"字号", []string{"小 · 12 px", "中 · 14 px", "大 · 18 px"}, []int{12, 14, 18}},
	{"黑色背景不透明度", []string{"25%", "50%", "75%", "90%", "100%"}, []int{25, 50, 75, 90, 100}},
}

func (c *monitorConfig) stripFields() []*int {
	return []*int{&c.Detail, &c.GraphWidth, &c.GraphSeconds, &c.RangeSeconds, &c.FontSize, &c.Opacity}
}

var positions = []string{"底部居中", "左上角", "右上角", "左下角", "右下角"}
var gameModes = []string{"关闭", "均衡 · 弹性显存", "性能 · 卸载并清理"}

func defaultMonitor() monitorConfig {
	return monitorConfig{gameConfig: gameConfig{Mode: gamePerformance, Percent: 15, DedicatedMiB: 2048, MiB: 1024, Sustain: 5, Cooldown: 15},
		HideHUDInGame: true,
		GraphWidth:    140, GraphSeconds: 30, RangeSeconds: 10, Detail: 2, FontSize: 14, Opacity: 90}
}
func (c *gameConfig) thresholds() []*int {
	return []*int{&c.Percent, &c.Sustain, &c.DedicatedMiB, &c.MiB, &c.Cooldown}
}
func (c monitorConfig) valid() bool {
	for i, p := range c.stripFields() {
		if !slices.Contains(stripOptions[i].values, *p) {
			return false
		}
	}
	return c.Position >= 0 && c.Position < len(positions) && c.Mode >= 0 && c.Mode < len(gameModes) &&
		c.Percent >= 1 && c.Percent <= 100 && c.MiB >= 1 && c.MiB <= 1048576 &&
		c.DedicatedMiB >= 1 && c.DedicatedMiB <= 1048576 &&
		c.Sustain >= 1 && c.Sustain <= 300 && c.Cooldown >= 0 && c.Cooldown <= 3600 &&
		len(c.Include) <= 4096 && len(c.Exclude) <= 4096
}
func (m *monitorState) config() monitorConfig {
	if c := m.settings.Load(); c != nil {
		return *c
	}
	return defaultMonitor()
}
func (m *monitorState) resourceGameBusy() bool {
	return m.config().Mode != gameOff && m.game.Load().busy(time.Now())
}
func (m *monitorState) load(dir string) {
	c := defaultMonitor()
	if readJSON(filepath.Join(dir, "monitor.json"), &c) == nil && c.valid() {
		m.settings.Store(&c)
	}
}
func (a *application) saveMonitor(c monitorConfig) bool {
	if !c.valid() {
		a.detail("请检查百分比、显存和时间范围", true)
		return false
	}
	if c.Mode != gameOff {
		c.LastGameMode = gameOff // The active Mode already records the preference.
	} else if prev := a.monitor.config().Mode; prev != gameOff {
		c.LastGameMode = prev
	}
	dir := a.backend.stateDir()
	data, err := json.Marshal(c)
	if err == nil {
		err = os.MkdirAll(dir, 0700)
	}
	if err == nil {
		err = atomicWrite(filepath.Join(dir, "monitor.json"), data)
	}
	if err != nil {
		a.detail("无法保存监控设置："+err.Error(), true)
		return false
	}
	a.monitor.settings.Store(&c)
	a.syncOverlayControls()
	a.updateOverlay()
	a.renderGameStatus()
	return true
}
func (a *application) syncOverlayControls() {
	c := a.monitor.config()
	caption := "HUD：关"
	if c.Overlay {
		caption = "HUD：开"
	}
	a.text(overlayToggle, caption)
	caption = "游戏时隐藏 HUD：关"
	if c.HideHUDInGame {
		caption = "游戏时隐藏 HUD：开"
	}
	a.text(overlayGameToggle, caption)
	send.Call(a.controls[overlayPosition].handle, 0x14e, uintptr(c.Position), 0)
	for i, p := range c.stripFields() {
		send.Call(a.controls[stripChoice+i].handle, 0x14e, uintptr(slices.Index(stripOptions[i].values, *p)), 0)
	}
}

func detailCardOrigin(row int) (x, y int) {
	return 182 + 276*(row%2), 54 + 110*(row/2)
}

func (a *application) buildPerformance() {
	page := performancePage
	label := func(id int, s string, x, y, w int, font uintptr) {
		h := 20
		if font == a.heading {
			h = 26
		}
		a.add(page, id, "STATIC", s, 0xc080, x, y, w, h, font)
	}
	button := func(id int, s string, x, y, w int) { a.add(page, id, "BUTTON", s, 0x1000b, x, y, w, 30, a.font) }
	combo := func(id int, names []string, x, y, w int) {
		a.add(page, id, "COMBOBOX", "", 0x210003, x, y, w, 180, a.font)
		for _, name := range names {
			send.Call(a.controls[id].handle, 0x143, 0, str(name))
		}
	}
	button(perfBack, "‹ 首页", 182, 19, 58)
	button(perfLive, "实时", 244, 19, 46)
	button(perfHistory, "30分钟", 294, 19, 61)
	button(hardwareToggle, "硬件", 359, 19, 48)
	button(overlayToggle, "", 411, 19, 73)
	combo(overlayPosition, positions, 488, 19, 96)
	button(stripOpen, "HUD设置", 588, 19, 73)
	button(perfGame, "游戏监测", 665, 19, 64)
	for i := range resourceRows {
		x, y := detailCardOrigin(i)
		label(detailLabel+i, "", x+4, y+2, detailCardWidth-8, a.font)
		top := 23
		if i == 4 || i == 5 {
			top = diskPlotTop
			a.add(page, diskDetail+i-4, "STATIC", "", 0xc080, x+plotInset, y+22, detailCardWidth-2*plotInset, 18, a.small)
		}
		a.add(page, detailGraph+i, "STATIC", "", 0x10d, x+plotInset, y+top, detailCardWidth-2*plotInset, 103-top, a.small)
	}
	a.add(page, eventStrip, "STATIC", "", 0x10d, 191, 448, 529, 16, a.small)
	label(eventCaption, "", 191, 468, 164, a.small)
	for i := range peakNames {
		a.add(page, peakButton+i, "BUTTON", "", 0x1000b, 357+i*122, 466, 119, 22, a.small)
	}
	cpu := "CPU"
	if k, e := registry.OpenKey(registry.LOCAL_MACHINE, `HARDWARE\DESCRIPTION\System\CentralProcessor\0`, registry.QUERY_VALUE); e == nil {
		if name, _, e := k.GetStringValue("ProcessorNameString"); e == nil {
			cpu = strings.TrimSpace(name)
		}
		k.Close()
	}
	label(cpuInfo, fmt.Sprintf("%d 逻辑处理器   %s", runtime.NumCPU(), cpu), 186, 392, 541, a.small)
	label(gpuInfo, "", 186, 412, 541, a.small)
	label(weightInfo, "", 186, 432, 541, a.small)
	label(471, performanceHint, 186, 452, 541, a.small)
	label(gameInfo, "", 186, 472, 541, a.small)

	page = stripPage
	button(stripBack, "‹ 实时性能", 186, 20, 110)
	label(490, "HUD设置", 314, 23, 200, a.heading)
	for i, opt := range stripOptions {
		y := 76 + i*46
		label(491+i, opt.label, 188, y, 155, a.font)
		combo(stripChoice+i, opt.names, 350, y-4, 360)
	}
	button(overlayGameToggle, "", 188, 348, 170)
	label(499, "确认游戏后隐藏，切窗及冷却期间保持；资源模式关闭时也适用。", 188, 387, 535, a.font)
	label(497, "绿色 tok/s · 文字输出　 红色 it/s · Comfy 采样　 两条曲线独立缩放", 188, 420, 535, a.font)
	label(498, "↓ / ↑ 仅统计本轮实际输出。曲线宽度、时长和极值窗口可分别设置。", 188, 450, 535, a.font)
	a.syncOverlayControls()
	page = gamePage
	button(gameBack, "‹ 实时监控", 186, 20, 110)
	label(472, "游戏监测", 314, 23, 200, a.heading)
	button(gameSave, "保存设置", 613, 20, 110)
	label(473, "资源模式", 188, 74, 110, a.font)
	combo(gameMode, gameModes, 300, 70, 220)
	label(474, "均衡仅调整兼容模型。性能模式卸载就绪模型并尝试已授权清理。", 188, 107, 536, a.font)
	label(475, "退出游戏并冷却后恢复；手动操作优先。切换窗口不会结束监测。", 188, 132, 536, a.font)
	for i, name := range []string{"3D 占用 %", "持续秒数", "独显直判 MiB", "低余量门槛 MiB", "冷却秒数", "包含 EXE", "排除 EXE"} {
		x, y, w := 188+270*(i%2), 171+36*(i/2), 110
		if i >= 5 {
			x, y, w = 188, 356+34*(i-5), 396
		}
		label(480+i, name, x, y, 130, a.font)
		a.add(page, gameField+i, "EDIT", "", 0x810080, x+136, y-4, w, 27, a.font)
	}
	d := defaultMonitor()
	label(476, "未知程序须持续前台、全屏或无边框且使用 D3D，并满足以下任一条件：", 188, 273, 540, a.small)
	label(479, fmt.Sprintf("① 进程 3D 达标（默认 %d%%）；② 进程独显用量达直判门槛（默认 %d MiB）。", d.Percent, d.DedicatedMiB), 188, 292, 540, a.small)
	label(487, fmt.Sprintf("③ 进程独显用量达低余量门槛（默认 %d MiB），且实测剩余显存 < %d MiB。", d.MiB, lowFreeVRAMMiB), 188, 311, 540, a.small)
	label(488, "已知游戏和包含项只需持续前台。单项读数缺失不影响其他可用条件。", 188, 330, 540, a.small)
	label(477, "程序文件名用分号分隔（如 PEAK.exe;Example.exe）。排除优先。", 188, 416, 535, a.font)
	label(478, "3D：1–100%   显存：1–1048576 MiB   持续：1–300 秒   冷却：0–3600 秒", 188, 440, 535, a.small)
	label(gameStatus, "", 188, 470, 535, a.font)
}
func (a *application) populateGame() {
	c := a.monitor.config()
	send.Call(a.controls[gameMode].handle, 0x14e, uintptr(c.Mode), 0)
	for i, p := range c.thresholds() {
		a.text(gameField+i, strconv.Itoa(*p))
	}
	a.text(gameField+5, c.Include)
	a.text(gameField+6, c.Exclude)
	a.renderGameStatus()
}
func (a *application) monitorCommand(id, n int) bool {
	if a.closing {
		return false
	}
	telemetry := id >= resourceGraph && id < resourceGraph+resourceRows/2 ||
		id >= resourceName && id < resourceName+resourceRows ||
		id >= resourceValue && id < resourceValue+resourceRows
	if telemetry && n == 0 && a.page == homePage {
		a.navigate(performancePage)
		user.NewProc("SetFocus").Call(a.controls[navMonitor].handle)
		return true
	}
	if n == 1 && (id == overlayPosition || id >= stripChoice && id < stripChoice+len(stripOptions)) {
		c := a.monitor.config()
		idx := listIndex(a.controls[id].handle, 0x147)
		if id == overlayPosition {
			c.Position = idx
		} else {
			i := id - stripChoice
			if idx < 0 || idx >= len(stripOptions[i].values) {
				return true
			}
			*c.stripFields()[i] = stripOptions[i].values[idx]
		}
		if !a.saveMonitor(c) {
			a.syncOverlayControls()
		}
		return true
	}
	if n != 0 {
		return false
	}
	if id >= detailGraph && id < detailGraph+resourceRows && a.page == performancePage {
		a.selectMonitorPoint(id - detailGraph)
		return true
	}
	if id >= eventStrip && id < peakButton+3 && a.page == performancePage {
		a.timelineCommand(id)
		return true
	}
	switch id {
	case perfLive, perfHistory:
		defer a.batchPageRedraw()()
		a.resourceView.long = id == perfHistory
		a.resourceView.picked = monitorPoint{}
		a.resourceView.events.selected = monitorEvent{}
		a.layoutTimeline()
		for _, button := range []int{perfLive, perfHistory} {
			user.NewProc("InvalidateRect").Call(a.controls[button].handle, 0, 0)
		}
		a.renderPerformance(a.monitor.sample)
	case hardwareToggle:
		a.showHardwareInfo(!a.hardwareInfoVisible)
		a.refreshResourcePage()
	case perfBack:
		a.navigate(homePage)
	case perfGame:
		a.navigate(gamePage)
	case stripOpen:
		a.navigate(stripPage)
	case gameBack, stripBack:
		a.navigate(performancePage)
	case overlayToggle:
		c := a.monitor.config()
		c.Overlay = !c.Overlay
		a.saveMonitor(c)
	case overlayGameToggle:
		c := a.monitor.config()
		c.HideHUDInGame = !c.HideHUDInGame
		a.saveMonitor(c)
	case gameSave:
		c := a.monitor.config()
		c.Mode = listIndex(a.controls[gameMode].handle, 0x147)
		value := func(i int) string { return strings.TrimSpace(controlValue(a.controls[gameField+i].handle)) }
		for i, p := range c.thresholds() {
			v, err := strconv.Atoi(value(i))
			if err != nil {
				a.detail("请输入整数", true)
				return true
			}
			*p = v
		}
		c.Include, c.Exclude = value(5), value(6)
		if a.saveMonitor(c) {
			a.detail("游戏监测设置已保存", false)
			a.navigate(performancePage)
		}
	default:
		return false
	}
	return true
}
func (a *application) renderGameStatus() {
	c := a.monitor.config()
	s := "游戏资源 · " + gameModes[c.Mode]
	if c.Mode == gameOff && c.HideHUDInGame {
		s += " · HUD 自动隐藏仍启用"
	} else if p := a.monitor.status.Load(); p != nil && c.Mode != gameOff {
		s += "   " + *p
	}
	if a.page == performancePage && a.hardwareInfoVisible {
		a.textIfChanged(gameInfo, s)
	} else if a.page == gamePage {
		a.textIfChanged(gameStatus, s)
	}
}
func (a *application) showHardwareInfo(on bool) {
	defer a.batchPageRedraw()()
	a.hardwareInfoVisible = on
	a.layoutTimeline()
	for _, id := range []int{cpuInfo, gpuInfo, weightInfo, 471, gameInfo} {
		show.Call(a.controls[id].handle, boolWord(on)*5)
	}
	for _, id := range []int{detailGraph + 6, detailGraph + 7, detailLabel + 6, detailLabel + 7} {
		show.Call(a.controls[id].handle, boolWord(!on)*5)
	}
	if on {
		a.text(hardwareToggle, "曲线")
	} else {
		a.text(hardwareToggle, "硬件")
	}
}

const performanceHint = "点曲线查看时间和数值 · 30分钟显示每5秒峰值 · 盘速亮点表示 >300 MB/s"

func (a *application) renderPerformance(s resourceSample) {
	if a.controls[detailGraph].handle == 0 {
		return
	}
	a.refreshTimeline()
	for i, v := range a.resourceView.values {
		if a.hardwareInfoVisible && i >= 6 {
			continue
		}
		switch i {
		case 0:
			v = cpuText(s, false)
		case 1, 3:
			h := a.resourceView.history[i]
			if fraction := h.values[(h.next+historyLength-1)%historyLength]; fraction.valid {
				v += " (" + decimal(fraction, "%") + ")"
			}
		case 2:
			v = decimal(s.gpu, "%") + "(" + decimal(s.temperature, "°C") + ") " + decimal(s.power, "W")
			if !s.gpu.valid && s.gpuState != "" {
				v += "   " + s.gpuState
			}
		}
		caption := a.resourceView.names[i] + "   " + v
		if notice := a.diskContextFor(i); notice != nil {
			caption = notice.windowTitle(i)
		}
		metrics := s.diskIO
		if p := a.resourceView.picked; p.valid && !p.at.IsZero() && a.resourceView.pickRow == i {
			caption = monitorCaption(a.resourceView.names[i], i, p)
			metrics = diskMetrics{}
			if p.disk != nil {
				metrics = *p.disk
			}
		}
		if i == 4 || i == 5 {
			if ev := a.resourceView.events.selected; a.resourceView.long && !a.hardwareInfoVisible && ev.disk != nil {
				metrics = ev.disk.metrics
				caption = monitorCaption([2]string{"事件读", "事件写"}[i-4], i, monitorPoint{reading: ev.disk.rate[i-4], at: ev.at})
			}
			a.textIfChanged(diskDetail+i-4, metrics.caption(i))
		}
		a.textIfChanged(detailLabel+i, caption)
		user.NewProc("InvalidateRect").Call(a.controls[detailGraph+i].handle, 0, 0)
	}
	if !a.hardwareInfoVisible {
		return
	}
	hint := performanceHint
	if !s.cpuTemperature.valid || !s.cpuPower.valid {
		hint = "CPU --：无有效封装数据，可选 HWiNFO 共享内存或 LHM 本机 8085"
	} else if s.cpuSource != "" {
		hint = "CPU：" + s.cpuSource + " · 点曲线查看时间和数值 · 盘速亮点 >300 MB/s"
	}
	a.textIfChanged(471, hint)
	if s.gpuName == "" {
		s.gpuName = "GPU 0"
	}
	if s.weight == "" {
		s.weight = "—"
	}
	a.textIfChanged(gpuInfo, fmt.Sprintf("%s   %s   风扇 %s", s.gpuName, decimal(s.clock, " MHz"), decimal(s.fan, "%")))
	a.textIfChanged(weightInfo, "模型盘（整卷吞吐）  "+s.weight)
	a.renderGameStatus()
}
