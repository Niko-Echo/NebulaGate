package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

const (
	className    = "NativeStrataBasaltPreview"
	title        = "NebulaGate"
	windowStyle  = 0x02ca0000 // Caption, system menu, minimize box and WS_CLIPCHILDREN.
	msgTray      = 0x8001
	msgTask      = 0x8002
	msgGameEntry = 0x8003
)

const (
	timerModel = iota + 1
	timerResources
	timerStatus
	timerObservation
	timerCaptionDrag
	timerLoadFrame
	wmEnterSizeMove = 0x0231
	wmExitSizeMove  = 0x0232
)

var launcherTimers = [...]struct{ id, ms uintptr }{
	{timerModel, 3000}, {timerResources, 1000}, // independent 2s token and 2s/5s host schedules
	{timerStatus, 500}, {timerObservation, 2500},
}

var launcherAccent = rgb(59, 130, 246)

const (
	homePage = iota + 1
	libraryPage
	settingsPage
	performancePage
	gamePage
	stripPage
	enginePage
)

const (
	navHome = 100 + iota
	navLibrary
	navSettings
	exitApp
	textChoice
	modelStatus
	engineChoice
	stopModel
	localStatus
	remoteStatus
	gatewayToggle
	shareToggle
	authorize
	copyRemote
	copyLocal
	copyGatewayKey
	modelList
	importModel
	removeModel
	sourceText
	versionList
	saveModel
	checkModel
	startModel
	_
	_
	_
	_
	_
	footer
	cleanCache
	cacheToggle
	cacheAfterToggle
	cacheStatus
	quickLoad
	quickClean
	lastReadyText
	homeCacheStatus
	cacheAdminButton
	imageChoice
	comfyChoice
	modeChoice
	imageModelStatus
	textAdvanced
	imageAdvanced
	navMonitor
)

type control struct {
	handle uintptr
	page   int
}

type application struct {
	roundTwo
	hardwareInfoVisible           bool
	batchingPage                  bool
	hwnd, instance, taskbar       uintptr
	trayIcon                      trayIcon
	background, card, input       uintptr
	chrome, slot                  uintptr
	font, heading, hero, small    uintptr
	brand, brandTitleFont         uintptr
	brandIcon, urlFont            uintptr
	controlErr                    error
	dpi                           int
	tray, closing, destroyed      bool
	page                          int
	controls                      map[int]control
	homeView                      uintptr
	homeItems                     []homeItem
	homeOffset, homeWheelDelta    int
	textPanel, imagePanel         advancedPanel
	helpView                      uintptr
	helpPanel                     *advancedPanel
	helpIndex                     int
	taskMu                        sync.Mutex
	tasks                         []func()
	taskPosted                    bool
	inSizeMove                    bool // UI-owned; writes also hold taskMu for queue producers
	captionDrag                   captionDrag
	dragRate                      dragRate
	pendingGameToast              uintptr
	home, libraryPath             string
	roots                         []engineRoot
	library                       library
	choices                       homeChoices
	homeVersions                  []string
	planned                       model
	reason                        string
	libraryErr                    error
	engines                       []installation
	modelIndex                    int
	pending                       *model
	versions                      []string
	busy, polling, pollingGateway bool
	modelOp                       *modelOperation
	forcing, confirming           bool
	modelGeneration               uint64
	sampling                      bool
	sampler                       resourceSampler
	resourceView                  resourceView
	monitor                       monitorState
	gameToast                     uintptr
	cancel                        context.CancelFunc
	engineChoices                 []release
	downloadProgress              int
	backend                       backend
	cacheAuto                     bool
	cacheAfter                    bool
	cacheAction                   string
	cacheSettingErr               error
	cacheAfterErr                 error
	shownCacheRun                 string
	shownCacheAfterRun            string
	shownRAM                      string
	child                         *gatewayChild
	gatewayIntent                 gatewayIntent
	wake                          chatWake
	wakeOp                        *wakeBatch
	idleRun                       string
	nextIdleCheck                 time.Time
	loadView                      loadIndicator
	motion                        loadMotion
	loadTicking                   bool
	manualCurve                   loadCurve
	readyRun                      string
	loadRun                       string
	loadSince, readyUntil         time.Time
	readyElapsed                  int
	wakeBindingIssue              string
	model                         serviceStatus
	shownModelPhase               string
	imageModel                    serviceStatus
	imageAssets                   portableImageAssets
	imageWorker                   *imageSupervisor
	gateway                       gatewayStatus
}

var app *application

func main() {
	if len(os.Args) > 1 && os.Args[1] == "--image-tool" {
		if err := imageTool(os.Args[2:], os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "--cache-client-v1" {
		serveCacheClient()
		return
	}
	runtime.LockOSThread()
	user.NewProc("SetProcessDPIAware").Call()
	local, err := os.UserCacheDir()
	if err != nil {
		alert(0, err.Error(), 16)
		return
	}
	exe, err := os.Executable()
	if err != nil {
		alert(0, err.Error(), 16)
		return
	}
	home := filepath.Join(local, "NativeLauncherPreview")
	if err := os.MkdirAll(home, 0700); err != nil {
		alert(0, err.Error(), 16)
		return
	}
	lock, err := syscall.CreateFile(utf16(filepath.Join(home, "preview.lock")), 0x40000000, 0, nil, 4, 0x00200000, 0)
	if err != nil {
		if hwnd, _, _ := user.NewProc("FindWindowW").Call(str(className), 0); hwnd != 0 {
			bringToFront(hwnd)
		} else {
			alert(0, "无法锁定预览目录："+err.Error(), 16)
		}
		return
	}
	defer syscall.CloseHandle(lock)

	exeDir := filepath.Dir(exe)
	app = &application{home: home, libraryPath: filepath.Join(home, "models.json"),
		backend: detectBackend(home, local, exeDir), roots: knownRoots(local, exeDir),
		gateway: gatewayPhases("unavailable", "unavailable"),
		page:    homePage, modelIndex: -1, controls: make(map[int]control)}
	app.dragRate = readDragRate(home)
	app.startup = startupState
	app.library, app.libraryErr = openLibrary(app.libraryPath)
	app.choices, err = readChoices(app.backend.stateDir())
	if err != nil {
		alert(0, err.Error(), 16)
		return
	}
	// The image backend worker runs beside the UI: it owns the single
	// ComfyUI slot and survives the UI thread entirely (no busy flag, no
	// control changes). Shutdown waits for an in-flight job to publish.
	app.monitor.load(app.backend.stateDir())
	app.includeWAI()
	app.imageWorker = startImageSupervisor(app)
	runErr := app.run()
	app.imageWorker.shutdown()
	if runErr != nil {
		alert(0, runErr.Error(), 16)
	}
}

func (a *application) px(n int) int { return (n*a.dpi + 48) / 96 }

func (a *application) run() error {
	a.instance, _, _ = kernel.NewProc("GetModuleHandleW").Call(0)
	cursor, _, _ := user.NewProc("LoadCursorW").Call(0, 32512)
	a.taskbar, _, _ = user.NewProc("RegisterWindowMessageW").Call(str("TaskbarCreated"))
	dpi := uintptr(96)
	if getDPI := user.NewProc("GetDpiForSystem"); getDPI.Find() == nil {
		dpi, _, _ = getDPI.Call()
	}
	a.dpi = max(96, int(dpi))
	var workArea rect
	if ok, _, _ := user.NewProc("SystemParametersInfoW").Call(0x30, 0, pointer(&workArea), 0); ok != 0 {
		a.dpi = min(a.dpi, max(72, min(int(workArea.Right-workArea.Left-24)*96/760, int(workArea.Bottom-workArea.Top-58)*96/540)))
	}
	a.createStyle()
	defer a.deleteStyle()
	bigIcon := loadIconResource(a.instance, brandIconID, iconSize(11, dpi))   // SM_CXICON
	smallIcon := loadIconResource(a.instance, brandIconID, iconSize(49, dpi)) // SM_CXSMICON
	for _, icon := range []uintptr{bigIcon, smallIcon} {
		if icon != 0 {
			defer destroyIcon.Call(icon)
		}
	}
	wc := windowClass{procedure: launcherWindowProc, instance: a.instance,
		icon: bigIcon, smallIcon: smallIcon, cursor: cursor, brush: a.background, name: utf16(className)}
	wc.size = uint32(unsafe.Sizeof(wc))
	if ok, _, err := registerWindowClass.Call(uintptr(unsafe.Pointer(&wc))); ok == 0 {
		return err
	}
	defer user.NewProc("UnregisterClassW").Call(str(className), a.instance)
	bounds := rect{Right: int32(a.px(760)), Bottom: int32(a.px(540))}
	adjustClientRect(&bounds, windowStyle, dpi)
	hwnd, _, err := createWindow.Call(0, str(className), str(title), windowStyle, 0x80000000, 0x80000000,
		uintptr(bounds.Right-bounds.Left), uintptr(bounds.Bottom-bounds.Top), 0, 0, a.instance, 0)
	if hwnd == 0 {
		return err
	}
	a.hwnd = hwnd
	defer func() {
		if !a.destroyed {
			user.NewProc("DestroyWindow").Call(hwnd)
		}
	}()
	var dark uint32 = 1
	if result, _, _ := dwm.NewProc("DwmSetWindowAttribute").Call(hwnd, 20, pointer(&dark), 4); result != 0 {
		dwm.NewProc("DwmSetWindowAttribute").Call(hwnd, 19, pointer(&dark), 4)
	}
	if err := a.buildControls(); err != nil {
		return err
	}
	stopGameWatch := a.monitor.startGameWatch(hwnd)
	defer stopGameWatch()
	defer a.startControl()()
	defer a.hideGameToast()
	intent, intentErr := readGatewayIntent(a.backend.stateDir())
	a.gatewayIntent = intent
	policy, policyErr := loadWakePolicy(a.backend.stateDir())
	a.wake.apply(policy)
	if policyErr != nil {
		a.text(footer, "自动唤醒配置读取或迁移失败，请检查设置")
	}
	a.navigate(homePage)
	a.updateOverlay()
	a.updateTray()
	show.Call(hwnd, 1)
	if a.libraryErr != nil {
		a.detail("模型库无法读取："+a.libraryErr.Error(), true)
	}
	user.NewProc("SetFocus").Call(a.controls[navHome].handle)
	a.startUITimers()
	a.poll()
	a.pollGateway()
	a.pollResources()
	a.work("正在发现本机组件…", func() (string, error) {
		child, restoreErr := intent.restore(a.backend, gatewayPort)
		if intent.Running {
			a.queue(func() { a.applyGatewayStart(child) })
		}
		found := discover(a.home, a.roots)
		a.queue(func() { a.engines = found; a.renderEngines() })
		if intentErr != nil {
			return intentErr.Error(), nil
		}
		if restoreErr != nil {
			return "未能恢复网关 · " + restoreErr.Error(), nil
		}
		if intent.Running {
			return "已扫描本机组件 · 已请求恢复网关", nil
		}
		return "已扫描本机组件 · 仅在确认后联网", nil
	})
	var msg message
	get := user.NewProc("GetMessageW")
	for {
		value, _, err := get.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if int32(value) <= 0 {
			if int32(value) < 0 {
				return err
			}
			break
		}
		a.dispatchMessage(&msg)
	}
	return nil
}

func (a *application) makeFont(size, weight int) uintptr {
	return a.makeTypeface("Microsoft YaHei UI", size, weight)
}

func (a *application) makeTypeface(face string, size, weight int) uintptr {
	h, _, _ := gdi.NewProc("CreateFontW").Call(uintptr(-a.px(size)), 0, 0, 0, uintptr(weight),
		0, 0, 0, 1, 0, 0, 5, 0, str(face))
	return h
}

func brush(color uintptr) uintptr {
	h, _, _ := createSolidBrush.Call(color)
	return h
}

func bringToFront(hwnd uintptr) {
	show.Call(hwnd, 9)
	user.NewProc("SetForegroundWindow").Call(hwnd)
}

func (a *application) add(page, id int, class, caption string, style uintptr, x, y, w, h int, font uintptr) {
	parent, left := a.hwnd, a.px(x)
	if page == homePage {
		parent, left = a.homeView, left-a.px(homeLeft)
		style |= 0x04000000 // WS_CLIPSIBLINGS: keep floating help above other controls.
		a.homeItems = append(a.homeItems, homeItem{id, x, y})
	}
	if class == "COMBOBOX" {
		style |= 0x0210 // CBS_HASSTRINGS | CBS_OWNERDRAWFIXED
	}
	handle, _, err := createWindow.Call(0, str(class), str(caption), 0x40000000|style, uintptr(left),
		uintptr(a.px(y)), uintptr(a.px(x+w)-a.px(x)), uintptr(a.px(y+h)-a.px(y)), parent, uintptr(id), a.instance, 0)
	a.controls[id] = control{handle, page}
	if handle == 0 {
		if a.controlErr == nil {
			a.controlErr = fmt.Errorf("无法创建控件 %d: %w", id, err)
		}
		return
	}
	send.Call(handle, 0x30, font, 1)
	if class == "COMBOBOX" {
		height := 30
		if page == homePage && id >= textPanelID {
			height = 25
		}
		if err := a.styleCombo(handle, height); err != nil && a.controlErr == nil {
			a.controlErr = err
		}
	} else if class == "BUTTON" {
		if ok, _, err := setSubclass.Call(handle, launcherButtonProc, launcherButtonProc, 0); ok == 0 && a.controlErr == nil {
			a.controlErr = fmt.Errorf("无法设置按钮 %d: %w", id, err)
		}
	}
}

func (a *application) buildControls() error {
	label := func(page, id int, caption string, x, y, w, h int, font uintptr) {
		a.add(page, id, "STATIC", caption, 0x4000, x, y, w, h, font)
	}
	button := func(page, id int, caption string, x, y, w int) {
		a.add(page, id, "BUTTON", caption, 0x10000|0x000b, x, y, w, 30, a.font)
	}
	label(0, sidebarBrandTitle, title, sidebarBrandTextLeft, sidebarBrandCenterY-sidebarBrandTextHeight/2,
		100, sidebarBrandTextHeight, a.brandTitleFont)
	for i, item := range []struct {
		id      int
		caption string
	}{{navHome, "首页"}, {navLibrary, "模型库"}, {navEngines, "引擎库"}, {navMonitor, "实时监控"}, {navSettings, "设置"}} {
		a.add(0, item.id, "BUTTON", item.caption, 0x1000b, 10, 64+i*38, 136, 34, a.font)
	}
	a.add(0, exitApp, "BUTTON", "退出 "+title, 0x1000b, 10, 494, 136, 32, a.small)
	a.add(0, footer, "STATIC", "就绪", 0x4280, 172, 506, 568, 34, a.small)

	if err := a.createHomeView(); err != nil {
		return err
	}
	combo := func(id, x, y, w int) {
		a.add(homePage, id, "COMBOBOX", "", 0x10000|0x00200000|3, x, y, w, 180, a.font)
		send.Call(a.controls[id].handle, 0x0160, uintptr(a.px(min(520, 735-x))), 0)
	}
	compact := func(id int, caption string, x, y, w int) {
		a.add(homePage, id, "BUTTON", caption, 0x1000b, x, y, w, 24, a.small)
	}
	status := func(id int, caption string, x, y, w int) {
		a.add(homePage, id, "STATIC", caption, 0x000d, x, y, w, 22, a.small)
	}
	combo(textChoice, 184, 26, 220)
	combo(engineChoice, 412, 26, 148)
	button(homePage, quickLoad, "一键加载", 568, 26, 76)
	button(homePage, stopModel, "卸载模型", 652, 26, 76)
	status(modelStatus, "●  正在读取状态…", 184, 64, 376)
	compact(quickClean, "立即清理", 568, 63, 76)
	compact(textAdvanced, "高级 ▾", 662, 63, 66)
	label(homePage, lastReadyText, "", 184, 92, 544, 17, a.small)
	a.textPanel.app = a
	a.textPanel.build()
	combo(imageChoice, 184, 137, 188)
	combo(comfyChoice, 380, 137, 142)
	a.add(homePage, 213, "STATIC", "图片调用", 0x4280, 530, 137, 52, 30, a.small)
	combo(modeChoice, 588, 137, 66)
	compact(imageAdvanced, "高级 ▾", 662, 172, 66)
	status(imageModelStatus, "", 184, 173, 470)
	a.imagePanel.app, a.imagePanel.image = a, true
	a.imagePanel.build()
	if err := a.createAdvancedHelp(); err != nil {
		return err
	}
	a.buildPerformance()
	a.buildResourceControls()
	label(homePage, 211, "API 网关与远程共享", 184, gatewayTop+10, 544, 20, a.brand)
	for row, slot := range []struct{ status, copy int }{{localStatus, copyLocal}, {remoteStatus, copyRemote}} {
		y := gatewayTop + gatewayURLTop + row*36
		a.add(homePage, slot.status, "STATIC", "", 0x000d, 194, y+2, 444, 26, a.small)
		compact(slot.copy, "复制地址", 644, y+3, 80)
	}
	compact(gatewayToggle, "启动网关", 184, gatewayTop+110, 104)
	compact(shareToggle, "远程共享：关", 296, gatewayTop+110, 118)
	compact(authorize, "在浏览器中授权", 422, gatewayTop+110, 116)
	compact(copyGatewayKey, "复制网关密钥", 546, gatewayTop+110, 112)
	label(homePage, 212, "本机网关可独立运行。远程共享等待就绪模型，并使用独立的预览节点。", 184, gatewayTop+140, 544, 18, a.small)
	a.add(homePage, homeCacheStatus, "STATIC", "模型与权重保留在原位置。关闭窗口后可从通知区域重新打开。", 0x80, 184, 467, 544, 38, a.small)
	a.layoutHome()

	a.buildRoundTwo()
	a.renderModels()
	a.renderEngines()
	a.renderStatus()
	return a.controlErr
}

func (a *application) text(id int, text string) {
	setText.Call(a.controls[id].handle, str(strings.ReplaceAll(text, "\x00", "")))
}

func (a *application) textIfChanged(id int, text string) {
	// WM_SETTEXT on a visible owner-drawn control can paint synchronously.
	if controlValue(a.controls[id].handle) != text {
		a.text(id, text)
	}
}

func (a *application) enabled(id int, on bool) {
	var value uintptr
	if on {
		value = 1
	}
	enable.Call(a.controls[id].handle, value)
}

func (a *application) redraw() { user.NewProc("InvalidateRect").Call(a.hwnd, 0, 1) }

func windowVisible(h uintptr) bool {
	visible, _, _ := user.NewProc("IsWindowVisible").Call(h)
	return visible != 0
}

func (a *application) navigate(page int) {
	focus, _, _ := user.NewProc("GetFocus").Call()
	child, _, _ := user.NewProc("IsChild").Call(a.hwnd, focus)
	a.applyPage(page)
	// A subpage's Back button or an advanced editor may now be hidden.
	if child != 0 && !windowVisible(focus) && windowVisible(a.hwnd) {
		for _, id := range []int{navHome, navLibrary, navEngines, navMonitor, navSettings} {
			if a.navActive(id) {
				user.NewProc("SetFocus").Call(a.controls[id].handle)
				break
			}
		}
	}
	// pollResources checks IsWindowVisible, which is false during WM_SETREDRAW.
	if page == homePage || page == performancePage {
		a.refreshResourcePage()
		a.pollResources()
	}
}

// Only freeze the common parent. DefWindowProc clears WS_VISIBLE on FALSE
// and sets it on TRUE, so never pair these messages on a hidden/tray HWND
// or on children whose visibility is changing.
func (a *application) batchPageRedraw() func() {
	h := a.hwnd
	if a.batchingPage || !windowVisible(h) {
		return func() {}
	}
	const wmSetRedraw = 0x000b
	a.batchingPage = true
	send.Call(h, wmSetRedraw, 0, 0)
	return func() {
		send.Call(h, wmSetRedraw, 1, 0)
		a.batchingPage = false
		user.NewProc("RedrawWindow").Call(h, 0, 0, 0x85) // INVALIDATE | ERASE | ALLCHILDREN
	}
}

func (a *application) applyPage(page int) {
	defer a.batchPageRedraw()()
	a.dismissAdvancedHelp()
	a.page = page
	show.Call(a.homeView, boolWord(page == homePage)*5)
	for _, c := range a.controls {
		if c.page == homePage {
			continue
		}
		show.Call(c.handle, boolWord(c.page == 0 || c.page == page)*5)
	}
	if page == homePage {
		a.renderImageStatus()
		a.refreshLastReady()
	} else if page == performancePage {
		a.showHardwareInfo(false)
	} else if page == gamePage {
		a.populateGame()
	} else if page == settingsPage {
		a.renderSoftware()
		a.refreshCacheSetting()
	} else if page == libraryPage {
		a.renderRows()
	} else if page == enginePage {
		a.syncPicks()
		a.renderEngineSelection()
	}
}

func (a *application) detail(detail string, failed bool) {
	if failed {
		a.text(footer, "操作未完成 · "+strings.SplitN(detail, "\n", 2)[0])
		alert(a.hwnd, detail, 16)
	} else {
		a.text(footer, detail)
	}
}

func (a *application) queue(callback func()) {
	a.taskMu.Lock()
	defer a.taskMu.Unlock()
	a.tasks = append(a.tasks, callback)
	a.postTaskLocked()
}

// Coalesce wakeups while retaining every completion in FIFO order. Producers
// can finish even while User32 owns the message pump.
func (a *application) postTaskLocked() {
	if !a.inSizeMove && !a.taskPosted && len(a.tasks) != 0 && a.hwnd != 0 {
		ok, _, _ := post.Call(a.hwnd, msgTask, 0, 0)
		a.taskPosted = ok != 0
	}
}

func (a *application) takeTask() func() {
	a.taskMu.Lock()
	defer a.taskMu.Unlock()
	a.taskPosted = false
	if a.inSizeMove || len(a.tasks) == 0 {
		return nil
	}
	apply := a.tasks[0]
	a.tasks[0] = nil
	a.tasks = a.tasks[1:]
	if len(a.tasks) == 0 {
		a.tasks = nil
	}
	a.postTaskLocked()
	return apply
}

func (a *application) work(label string, action func() (string, error)) {
	if a.busy || a.closing || a.forcing {
		return
	}
	a.busy = true
	doneTask := slots.activity.begin()
	op := a.modelOp
	wake := a.wakeOp
	a.text(footer, label)
	a.updateButtons()
	go func() {
		detail, err := action()
		a.queue(func() {
			a.busy, a.cancel = false, nil
			doneTask()
			accepted := err == nil && !a.closing && !a.forcing && op != nil && op.next != "" && !op.canceled.Load() && a.model.Run == op.next && a.model.Phase == "ready"
			if wake != nil {
				a.wakeOp = nil
				reason := ""
				if err != nil || a.closing || a.forcing || op == nil || op.canceled.Load() || !a.wake.mode().allowed() || a.wake.listener.Load() == nil || a.wakeGameBlock() != "" {
					reason = "Model load failed or interrupted."
				}
				a.wake.mu.Lock()
				accepted = accepted && reason == "" && a.wake.active == wake && wake.waiting > 0 && time.Since(wake.since) < wake.limit()
				a.wake.mu.Unlock()
				a.wake.finish(wake, reason)
			}
			if op != nil && op.next != "" {
				since := op.since
				if wake != nil {
					since = wake.since
				}
				if accepted {
					a.readyRun = op.next
					a.readyElapsed = max(0, int(time.Since(since).Seconds()))
					a.readyUntil = time.Now().Add(4 * time.Second)
					go op.learn(filepath.Join(a.backend.stateDir(), op.next), since, accepted)
				} else {
					// A failed replacement can leave the old engine ready.
					// It is not a successful finish for this animation.
					a.motion = loadMotion{}
					a.loadTimer(false)
				}
				a.loadRun, a.loadSince = "", time.Time{}
			}
			a.modelOp = nil
			if op != nil {
				a.wake.manual.CompareAndSwap(op, nil)
				op.cancel()
				a.modelGeneration++
			}
			a.updateButtons()
			a.redraw()
			// A confirmed emergency request owns the result and status read.
			if op == nil || !op.canceled.Load() && !a.forcing {
				if err != nil && !a.closing {
					if wake != nil {
						a.text(footer, "远程唤醒失败 · "+err.Error())
					} else {
						a.detail(err.Error(), true)
					}
				} else {
					a.detail(detail, false)
				}
			}
			if a.closing && !a.forcing {
				a.finishExit()
			} else {
				a.poll()
				a.pollGateway()
			}
		})
	}()
}

func (a *application) poll() {
	if a.polling || a.closing {
		return
	}
	a.polling = true
	previousModel := a.model
	checkIdle := a.observeIdle(time.Now())
	generation := a.modelGeneration
	go func() {
		model, err := a.backend.modelStatus()
		record, recordErr := a.backend.lastReady()
		sourceOK := recordErr == nil && regular(record.Source)
		idleOK := checkIdle && err == nil && model.Phase == "ready" && model.Run == previousModel.Run && idleQueueClear(a.backend.stateDir())
		cacheRun, cacheText := a.backend.activeCacheReport()
		afterRun, afterText := a.backend.activeCacheAfterReport()
		ram := a.backend.lastRAM()
		a.queue(func() {
			a.polling = false
			if generation != a.modelGeneration {
				a.poll()
				return
			}
			a.wakeBindingIssue = ""
			if !sourceOK {
				a.wakeBindingIssue = "缺少上次就绪配置"
			} else if _, ok := resolveEngine(a.engines, record.model); !ok {
				a.wakeBindingIssue = "绑定引擎不可用"
			}
			if !a.busy && cacheRun != "" && cacheRun != a.shownCacheRun {
				a.shownCacheRun = cacheRun
				a.showCacheReport("加载前 · " + cacheText)
			}
			if !a.busy && afterRun != "" && afterRun != a.shownCacheAfterRun {
				a.shownCacheAfterRun = afterRun
				a.showCacheReport("卸载后 · " + afterText)
			}
			if ram != "" && ram != a.shownRAM {
				a.shownRAM = ram
				a.showCacheReport("最近清理 · " + ram)
			}
			if a.model == previousModel {
				a.model = model
				if err != nil && a.model.Phase == "" {
					a.model.Phase = "unavailable"
				}
				if model != previousModel && modelLive(model.Phase) && a.page == homePage {
					a.refreshLastReady()
				}
			}
			if idleOK && a.commitIdle(previousModel.Run) {
				a.text(footer, "空闲到时 · 已请求正常卸载文字模型")
			}
			a.renderStatus()
		})
	}()
}

func (a *application) pollGateway() {
	if a.pollingGateway || a.closing {
		return
	}
	a.pollingGateway = true
	child, intent := a.child, a.gatewayIntent
	go func() {
		status := a.backend.gatewayStatus(child, gatewayPort)
		a.queue(func() {
			a.pollingGateway = false
			if a.closing || a.child != child || a.gatewayIntent != intent {
				return
			}
			if child != nil && !a.busy {
				select {
				case <-child.done:
					a.wake.listener.Store(nil)
					a.child = nil
					a.gateway = gatewayPhases("failed", "stopped")
					a.detail("本窗口启动的网关已退出", false)
					a.renderStatus()
					a.pollGateway()
					return
				default:
				}
			}
			if child != nil || status.Gateway.Phase != "stopped" || a.gateway.Gateway.Phase != "failed" {
				a.gateway = status
			}
			a.renderStatus()
		})
	}()
}

func (a *application) close() {
	a.closing = true
	a.wake.listener.Store(nil)
	a.hideOverlay()
	a.hideGameToast()
	if a.cancel != nil {
		a.cancel()
	}
	a.updateButtons()
	if !a.busy && !a.forcing {
		a.finishExit()
	}
}

func (a *application) finishExit() {
	child := a.child
	if child == nil {
		user.NewProc("DestroyWindow").Call(a.hwnd)
		return
	}
	a.child = nil
	a.text(footer, "正在停止预览网关…")
	go func() {
		_ = child.stop()
		a.queue(func() { user.NewProc("DestroyWindow").Call(a.hwnd) })
	}()
}

func listIndex(handle uintptr, message uintptr) int {
	value, _, _ := send.Call(handle, message, 0, 0)
	return int(value)
}

func engineLabel(engine string) string {
	if engine == portableEngine {
		return "ComfyUI 便携"
	}
	if engine == "strata" {
		return "Strata q4-lite"
	}
	return "Basalt"
}

func (a *application) renderModels() {
	defer a.batchPageRedraw()()
	a.renderChoices()
	a.renderRows()
	a.renderBinding()
}

func (a *application) binding() (model, bool) {
	if a.pending != nil {
		return *a.pending, true
	}
	if a.modelIndex >= 0 && a.modelIndex < len(a.library.Models) {
		return a.library.Models[a.modelIndex], true
	}
	return model{}, false
}

func (a *application) renderBinding() {
	item, ok := a.binding()
	a.text(nameEdit, a.library.display(item))
	a.textIfChanged(startModel, "去首页")
	if item.Engine == portableEngine {
		a.textIfChanged(startModel, "按需加载")
	}
	if ok {
		a.text(sourceText, item.Source)
	} else {
		a.text(sourceText, "选择或导入模型")
	}
	a.updateButtons()
}
func (a *application) renderEngines() {
	defer a.batchPageRedraw()()
	a.includeWAI()
	a.renderChoices()
	a.renderRows()
	a.engineChoices = catalogVersions()
	for _, i := range a.engines {
		if !slices.ContainsFunc(a.engineChoices, func(r release) bool { return i.Engine == r.Engine && i.Version == r.Version }) {
			a.engineChoices = append(a.engineChoices, release{Engine: i.Engine, Version: i.Version})
		}
	}
	slices.SortStableFunc(a.engineChoices, func(x, y release) int {
		// Within each family only the patch number varies.
		if len(x.Version) != len(y.Version) {
			return len(y.Version) - len(x.Version)
		}
		return strings.Compare(y.Version, x.Version)
	})
	a.engineChoices = append(a.engineChoices, release{Engine: portableEngine, Version: portableVersion})
	a.readyVersions = map[string][]string{}
	a.invalidSlots = map[release]bool{}
	for _, r := range a.engineChoices {
		e, ok := resolveEngine(a.engines, model{Engine: r.Engine, Version: r.Version})
		if ok && a.usable(e) {
			a.readyVersions[r.Engine] = append(a.readyVersions[r.Engine], r.Version)
		}
		if !ok && trustedRelease(r) && filepath.IsAbs(a.home) {
			_, err := os.Lstat(filepath.Join(a.home, "engines", r.Engine, r.Version))
			a.invalidSlots[r] = !os.IsNotExist(err)
		}
	}
	a.syncPicks()
	a.renderEngineSelection()
	a.renderBinding()
}

func (a *application) renderEngineSelection() {
	for i := range families {
		r, ok := a.engineCardView(i)
		if !ok {
			a.text(engineNameID+i, engineLabel(families[i]))
			a.text(engineStatusID+i, "")
			a.text(enginePathID+i, "")
			continue
		}
		row := a.engineRow(r)
		a.textIfChanged(engineNameID+i, row.title)
		a.textIfChanged(engineStatusID+i, row.status)
		a.textIfChanged(enginePathID+i, row.detail)
	}
	a.updateButtons()
}

func phaseLabel(phase string) string {
	switch phase {
	case "running", "ready":
		return "已就绪"
	case "starting":
		return "正在启动…"
	case "stopping":
		return "正在停止…"
	case "loading":
		return "模型加载中…"
	case "standby":
		return "API 就绪 · 模型待机"
	case "waiting_for_model":
		return "等待就绪模型"
	case "awaiting_authorization":
		return "等待浏览器授权…"
	case "failed":
		return "运行失败"
	case "unhealthy":
		return "健康检查失败"
	case "unavailable":
		return "后台状态不可用"
	case "disabled":
		return "已关闭"
	default:
		return "未启动"
	}
}

func modelLive(phase string) bool {
	return slices.Contains([]string{"ready", "starting", "loading", "standby", "unhealthy", "stopping"}, phase)
}

func (a *application) renderTextStatus() {
	now := time.Now()
	v := a.loading(now)
	ready := a.model.Phase == "ready" && !a.forcing && !a.closing && a.modelOp == nil
	a.motion.observe(now, a.loadSince, v, ready)
	a.loadView = a.motion.frame(now)
	a.loadTimer(a.loadView.percent > 0 && a.page == homePage && !a.inSizeMove && a.panelShown())
	a.paintTextStatus()
}

func (a *application) paintTextStatus() {
	status := "●  " + phaseLabel(a.model.Phase)
	if modelLive(a.model.Phase) && a.model.Model != "" {
		status += " · " + a.model.Model
	}
	if a.loadView.percent > 0 {
		status = "●  " + a.loadView.caption()
	} else if !modelLive(a.model.Phase) {
		_, hint := a.wakeStandby()
		status += " · " + hint
		if a.reason != "" {
			status = "● " + a.reason + " · " + hint
		} else if _, _, guide := homePrompts(len(a.homeText), len(a.homeVersions)); guide != "" && a.model.Phase != "failed" {
			status = "● " + guide
		}
	} else if a.model.Phase == "ready" && a.idleLimit() > 0 {
		status = fmt.Sprintf("●  已就绪 · 空闲 %d/%d 分钟 · %s", int(slots.activity.idle(time.Now())/time.Minute), a.wake.policy().Idle, a.model.Model)
	}
	if a.shownModelPhase != a.model.Phase {
		a.shownModelPhase = a.model.Phase
		a.text(modelStatus, status) // The phase also drives the status color.
	} else {
		a.textIfChanged(modelStatus, status)
	}
}
func (a *application) renderStatus() {
	a.renderTextStatus()
	local, remote := a.gateway.Gateway, a.gateway.Remote
	a.textIfChanged(localStatus, "本机  ·  "+a.gatewayDisplay(local))
	remoteText := a.gatewayDisplay(remote)
	if remote.Phase == "failed" {
		remoteText = "共享失败 · 本机推理不受影响"
	} else if !a.gatewayIntent.Share && remote.Phase == "stopped" {
		remoteText = "已关闭"
	}
	a.textIfChanged(remoteStatus, "远程  ·  "+remoteText)
	gatewayText, shareText := "启动网关", "远程共享：关"
	if a.child != nil {
		gatewayText = "停止网关"
	} else if a.gatewayIntent.Running {
		gatewayText = "取消自动启动"
	}
	if a.gatewayIntent.Share {
		shareText = "远程共享：开"
	}
	if a.child == nil && (local.Phase == "running" || local.Phase == "starting") {
		if !a.gatewayIntent.Running {
			gatewayText = "外部网关"
		}
		shareText = "共享由外部管理"
		if a.gatewayIntent.Share {
			shareText = "关闭共享记忆"
		}
	}
	a.textIfChanged(gatewayToggle, gatewayText)
	a.textIfChanged(shareToggle, shareText)
	a.updateButtons()
}

func (a *application) gatewayDisplay(status serviceStatus) string {
	if status.URL != "" {
		return status.URL
	}
	return phaseLabel(status.Phase)
}

func (a *application) updateButtons() {
	a.wakeUI()
	available := a.modelActionsAvailable()
	item, ok := a.binding()
	a.enabled(importModel, available && a.libraryErr == nil)
	a.enabled(removeModel, available && a.libraryErr == nil && ok && a.pending == nil)
	a.enabled(saveModel, available && a.pending != nil && a.libraryErr == nil)
	a.enabled(checkModel, available && ok && a.pending == nil)
	image := item.Engine == portableEngine
	a.enabled(startModel, available && ok && a.pending == nil && (image && a.imageAssets.engine || !image))
	a.enabled(addLocal, available && a.libraryErr == nil)
	for _, id := range []int{filterAll, filterText, filterImage} {
		a.enabled(id, available)
	}
	for _, id := range []int{nameEdit, renameModel} {
		a.enabled(id, available && ok && a.pending == nil && a.libraryErr == nil)
	}
	a.enabled(textAdvanced, !a.closing)
	a.enabled(imageAdvanced, !a.closing)
	a.textPanel.updateEnabled()
	a.imagePanel.updateEnabled()
	a.enabled(quickLoad, a.canQuickLoad())
	for _, id := range []int{textChoice, engineChoice, imageChoice, comfyChoice, modeChoice} {
		a.enabled(id, available)
	}
	a.updateUnload()
	a.enabled(gatewayToggle, available && (a.child != nil || a.gatewayIntent.Running || a.canStartGateway()))
	a.enabled(shareToggle, available && a.canToggleSharing())
	a.enabled(copyLocal, a.gateway.Gateway.URL != "")
	a.enabled(copyRemote, a.canCopyRemote())
	hasAuthorization := a.child != nil && a.child.authorization() != ""
	copyLabel := "复制网关密钥"
	if hasAuthorization {
		copyLabel = "复制授权链接"
	}
	a.textIfChanged(copyGatewayKey, copyLabel)
	a.enabled(copyGatewayKey, available && a.child != nil && (hasAuthorization || a.gateway.Gateway.Phase == "running"))
	a.enabled(authorize, available && hasAuthorization)
	a.enabled(cleanCache, available)
	a.enabled(quickClean, available)
	a.enabled(cacheToggle, available)
	a.enabled(cacheAfterToggle, available)
	a.enabled(cacheAdminButton, available && a.cacheAction != "")
	a.enabled(refreshOfficial, available)
	a.enabled(importRuntime, available)
	for i := range families {
		id := engineActionID + i
		caption, on := "不可用", false
		if row, ok := a.engineCardView(i); ok {
			caption, on = a.engineActionState(row, available)
		}
		a.enabled(engineComboID+i, !a.closing && a.transfer.Engine != families[i])
		a.textIfChanged(id, caption)
		a.enabled(id, on)
	}
	a.syncSoftware(available, hasAuthorization)
}

func (a *application) importRecord() {
	path, err := pickJSON(a.hwnd)
	if err != nil {
		a.detail(err.Error(), true)
	}
	if path == "" {
		return
	}
	a.importPath(path)
}

func (a *application) importPath(path string) {
	item, err := a.localRecord(path)
	if err != nil {
		a.detail(err.Error(), true)
		return
	}
	a.modelIndex = slices.IndexFunc(a.library.Models, func(other model) bool {
		return nameKey(other) == nameKey(item)
	})
	a.pending = nil
	a.filter = 0
	if a.modelIndex < 0 {
		a.pending = &item
		a.text(footer, "请确认路径并保存模型。")
	}
	a.renderModels()
}

func (a *application) saveRecord() {
	item, ok := a.binding()
	if !ok || a.pending == nil || a.libraryErr != nil {
		return
	}
	if item.Engine == portableEngine {
		item.Version = portableVersion
	} else {
		item.Version = ""
	}
	next := a.library
	next.Models = slices.Clone(next.Models)
	if strings.EqualFold(item.Source, waiPath()) {
		next.HideWAI = false
	}
	current := a.modelIndex
	if a.pending != nil {
		current = len(next.Models)
		next.Models = append(next.Models, item)
	} else {
		next.Models[current] = item
	}
	if err := next.save(a.libraryPath); err != nil {
		a.detail(err.Error(), true)
		return
	}
	a.library, a.modelIndex, a.pending = next, current, nil
	if item.Engine != portableEngine && strings.EqualFold(a.choices.Source, item.Source) {
		c := a.choices
		c.Engine, c.Version = item.Engine, item.Version
		if !a.storeChoice(c) {
			a.renderModels()
			return
		}
	}
	a.text(footer, "已保存模型 · "+item.Name)
	a.renderModels()
}

func (a *application) removeRecord() {
	if a.modelIndex < 0 || a.modelIndex >= len(a.library.Models) || a.libraryErr != nil || a.pending != nil {
		return
	}
	if alert(a.hwnd, "移除此预览记录？源配置、模型和权重仍保留在原位置。", 4|32|256) != 6 {
		return
	}
	a.forgetRecord()
}
func (a *application) forgetRecord() {
	item := a.library.Models[a.modelIndex]
	next := a.library.withName(item, "")
	next.Models = slices.Delete(slices.Clone(next.Models), a.modelIndex, a.modelIndex+1)
	if strings.EqualFold(item.Source, waiPath()) {
		next.HideWAI = true
	}
	c := a.choices
	if strings.EqualFold(item.Source, c.Source) {
		c.Source, c.Engine, c.Version = "", "", ""
	}
	if c.WAI && strings.EqualFold(item.Source, c.imagePath()) {
		c.WAI, c.Portable, c.Checkpoint = false, false, ""
	}
	if c != a.choices && !a.storeChoice(c) {
		return
	}
	if err := next.save(a.libraryPath); err != nil {
		a.renderChoices()
		a.detail(err.Error(), true)
		return
	}
	a.library, a.modelIndex, a.pending = next, -1, nil
	a.renderModels()
	a.text(footer, "已移除预览记录")
}

func (a *application) scan() {
	a.work("正在发现本机组件…", func() (string, error) {
		found := discover(a.home, a.roots)
		a.queue(func() { a.engines = found; a.renderEngines() })
		return "已重新扫描组件", nil
	})
}

func (a *application) startDownload(r release) {
	prompt := fmt.Sprintf("下载 %s %s（%.1f MiB）？\n\n%s\n\nSHA-256：%s",
		engineLabel(r.Engine), r.Version, float64(r.Bytes)/(1<<20), r.URL, r.SHA256)
	if alert(a.hwnd, prompt, 4|32|256) != 6 {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.cancel = cancel
	a.transfer = r
	delete(a.failures, r)
	a.downloadProgress = 0
	a.rememberEnginePick(r)
	a.renderEngineSelection()
	a.redraw()
	a.work("正在连接官方发布源…", func() (string, error) {
		defer cancel()
		err := fetchRelease(ctx, downloadClient(), a.home, r, func(msg string, progress int) {
			a.queue(func() {
				a.downloadProgress = progress
				a.text(footer, msg)
				a.renderEngineSelection()
				if a.page == enginePage {
					a.invalidateProgress(r.Engine)
				}
			})
		})
		canceled := ctx.Err() != nil
		a.queue(func() {
			a.transfer = release{}
			if err != nil && !canceled {
				if a.failures == nil {
					a.failures = make(map[release]string)
				}
				a.failures[r] = "下载失败"
				if errors.Is(err, errHash) || strings.Contains(err.Error(), "不符") || strings.Contains(err.Error(), "不一致") {
					a.failures[r] = "校验失败"
				}
			}
			a.renderEngineSelection()
		})
		if canceled && err != nil {
			return "下载已取消，未发布组件", nil
		}
		if err != nil {
			return "", err
		}
		found := discover(a.home, a.roots)
		a.queue(func() { a.engines = found; a.renderEngines() })
		return "组件已通过 SHA-256 校验并发布", nil
	})
}

func (a *application) engineActionState(r release, available bool) (string, bool) {
	switch {
	case r == a.transfer:
		return "取消", a.cancel != nil && !a.closing
	case r.Engine == portableEngine:
		if !a.imageAssets.engine {
			return "本机未安装", false
		}
		if !a.choices.WAI || !a.imageAssets.weights {
			return "需选择绘图模型", false
		}
		if a.choices.Portable {
			return "当前使用", false
		}
		return "切换", available
	case hasVersion(a.engines, r):
		if a.choices.Engine == r.Engine && a.choices.Version == r.Version {
			return "当前使用", false
		}
		return "切换", available
	case trustedRelease(r) && !a.invalidSlots[r]:
		return "下载", available
	default:
		return "不可用", false
	}
}

func (a *application) engineAction(i int) {
	r, ok := a.engineCardView(i)
	if !ok || a.page != enginePage {
		return
	}
	action, enabled := a.engineActionState(r, !a.busy && !a.closing && !a.forcing)
	if !enabled {
		return
	}
	switch action {
	case "取消":
		a.cancel()
		a.cancel = nil
		a.renderEngineSelection()
	case "切换":
		c := a.choices
		if r.Engine == portableEngine {
			c.Portable = true
		} else {
			c.Engine, c.Version = r.Engine, r.Version
		}
		if a.storeChoice(c) {
			a.rememberEnginePick(r)
			a.navigate(homePage)
			a.renderChoices()
			a.renderEngineSelection()
		}
	case "下载":
		a.startDownload(r)
	}
}

func (a *application) runModel(action string) {
	item, ok := a.binding()
	if ok && a.pending == nil && item.Engine == portableEngine {
		a.imageRecord(item, action)
		return
	}
	engine, found := resolveEngine(a.engines, item)
	if ok && !found && action == "check" {
		a.renderRows()
		if item.Engine == "gguf" {
			meta, err := header(item.Source)
			if err != nil {
				a.detail(err.Error(), false)
			} else {
				a.detail(meta, false)
			}
			return
		}
		if err := checkTextFiles(item); err != nil {
			a.detail(err.Error(), false)
		} else {
			a.detail("模型路径检查通过 · 缺少绑定引擎，无法完成运行环境检查", false)
		}
		return
	}
	if !ok || !found || a.pending != nil {
		return
	}
	if action == "start" {
		if modelLive(a.model.Phase) || alert(a.hwnd, fmt.Sprintf("加载 %s？\n绑定：%s %s\n%s",
			a.library.display(item), engineLabel(item.Engine), item.Version, engine.Root), 4|32|256) != 6 || modelLive(a.model.Phase) {
			return
		}
	}
	a.runBoundModel(action, item, engine)
}

func (a *application) runBoundModel(action string, item model, engine installation) {
	b := a.backend
	wake := a.wakeOp
	label, success := "正在检查外部配置与路径…", "配置与外部文件检查通过"
	if action != "check" {
		label, success = "正在启动并验证模型…", "模型已通过后台就绪检查"
		b.operation = a.beginModel(true)
	}
	a.work(label, func() (string, error) {
		if action != "check" {
			release, err := b.operation.acquire()
			if err != nil {
				return "", err
			}
			defer release()
			if wake != nil {
				a.wake.mu.Lock()
				valid := a.wake.active == wake && wake.waiting > 0 && time.Since(wake.since) < wake.limit()
				a.wake.mu.Unlock()
				if !valid || a.wake.listener.Load() == nil || !a.wake.mode().allowed() || a.wakeGameBlock() != "" || slots.waiting.Load() != 1 {
					return "", errYieldSlot
				}
			}
		}
		report, err := b.modelAction(action, item, engine)
		if action != "check" && err == nil {
			run, e := b.activeRun()
			if e != nil || filepath.Base(run) != b.operation.next || !supervisorLive(run) || regular(filepath.Join(run, "stop")) {
				err = errRunChanged
			}
		}
		cacheRun, activeReport := a.backend.activeCacheReport()
		a.queue(func() {
			if action == "check" {
				a.renderRows()
			}
			if report != "" {
				if report == activeReport {
					a.shownCacheRun = cacheRun
				}
				a.showCacheReport("加载前 · " + report)
			}
			if action != "check" && err == nil && !a.forcing && !b.operation.canceled.Load() {
				if wake == nil {
					a.wake.resumeAuto()
				}
				a.model = serviceStatus{Phase: "ready", Model: item.Name, Run: b.operation.next}
				a.refreshLastReady()
				a.renderStatus()
			}
		})
		return success, err
	})
}

func (a *application) canStartGateway() bool {
	phase := a.gateway.Gateway.Phase
	return a.child == nil && (phase == "stopped" || phase == "failed")
}

func (a *application) copy(value string) {
	if err := copyText(a.hwnd, value); err != nil {
		a.detail(err.Error(), true)
	} else {
		a.text(footer, "已复制")
	}
}

func (a *application) command(id, notification int) {
	if notification == 0 || notification == 1 {
		defer slots.activity.begin()()
	}
	if id >= wakeSwitch && id <= wakeCooldownSwitch && (id == wakeIdle && notification == 1 || id != wakeIdle && notification == 0) && a.modelActionsAvailable() && !a.confirming {
		a.editWake(id)
		return
	}
	if a.monitorCommand(id, notification) {
		return
	}
	if notification == 7 { // CBN_DROPDOWN, including keyboard opening.
		a.dismissAdvancedHelp()
	}
	if d := a.panelFor(id); d != nil {
		d.command(id-d.base, notification)
		return
	}
	if page := navPage(id); page != 0 {
		if notification == 0 && !a.closing {
			a.navigate(page)
		}
		return
	}
	switch id {
	case textAdvanced, imageAdvanced:
		if notification == 0 && a.page == homePage && !a.closing {
			a.toggleAdvanced(id)
		}
	case exitApp:
		if !a.closing {
			a.close()
		}
	case modelList:
		if notification == 1 {
			idx := listIndex(a.controls[id].handle, 0x0188)
			if idx < 0 || idx >= len(a.visibleModels) {
				return
			}
			a.modelIndex, a.pending = a.visibleModels[idx], nil
			a.renderBinding()
		}
	case engineComboID, engineComboID + 1, engineComboID + 2:
		i := id - engineComboID
		if notification == 1 && a.page == enginePage && a.transfer.Engine != families[i] {
			if r, ok := a.engineCardView(i); ok {
				a.rememberEnginePick(r)
				a.renderEngineSelection()
			}
		}
		return
	case refreshOfficial:
		if notification == 0 && a.page == enginePage {
			a.refreshOfficial()
		}
		return
	case importRuntime:
		if notification == 0 && a.page == enginePage && !a.busy && !a.closing && !a.forcing {
			switch alert(a.hwnd, "导入本地引擎\n\n是：选择引擎目录\n否：选择目录内的 EXE 或组件清单", 3|32|256) {
			case 6:
				a.register(true)
			case 7:
				a.register(false)
			}
		}
		return
	case engineActionID, engineActionID + 1, engineActionID + 2:
		if notification == 0 {
			a.engineAction(id - engineActionID)
		}
		return
	case stopModel:
		if notification == 0 && !a.closing && !a.forcing && !a.confirming {
			a.unload()
		}
		return
	}
	if a.busy || a.closing || a.forcing {
		return
	}
	if notification == 0 && a.roundCommand(id) {
		return
	}
	switch id {
	case textChoice, engineChoice, imageChoice, comfyChoice, modeChoice:
		if notification == 1 {
			a.choose(id)
		}
	case importModel:
		a.importRecord()
	case saveModel:
		a.saveRecord()
	case removeModel:
		a.removeRecord()
	case checkModel:
		a.runModel("check")
	case startModel:
		if m, ok := a.binding(); ok && m.Engine != portableEngine {
			c := a.choices
			c.Source = m.Source
			if c.Version == "" {
				c.Engine, c.Version = m.Engine, m.Version
			}
			if a.storeChoice(c) {
				a.navigate(homePage)
				a.renderChoices()
				a.updateButtons()
			}
		} else {
			a.runModel("start")
		}
	case quickLoad:
		a.preflight()
		a.renderStatus()
		a.updateButtons()
		if item, ok := a.homeModel(); ok {
			if eng, found := resolveEngine(a.engines, item); found && !modelLive(a.model.Phase) {
				a.runBoundModel("start", item, eng)
			}
		} else if a.choices.Source == "" {
			a.loadLastReady()
		}
	case cleanCache, quickClean:
		a.cleanCache()
	case cacheToggle:
		a.toggleCacheSetting()
	case cacheAfterToggle:
		a.toggleCacheAfterSetting()
	case cacheAdminButton:
		a.changeCacheAuthorization()
	case gatewayToggle:
		a.toggleGateway()
	case shareToggle:
		a.toggleSharing()
	case authorize:
		if a.child != nil {
			if url := a.child.authorization(); loginURL.MatchString(url) {
				if err := openURL(a.hwnd, url); err != nil {
					a.detail(err.Error(), true)
				}
			}
		}
	case copyLocal:
		a.copy(a.gateway.Gateway.URL)
	case copyRemote:
		if a.canCopyRemote() {
			a.copy(a.gateway.Remote.URL)
		}
	case copyGatewayKey:
		if a.child == nil {
			return
		}
		if prompt := a.child.authorization(); loginURL.MatchString(prompt) {
			a.copy(prompt)
		} else if a.gateway.Gateway.Phase == "running" {
			if key, err := readBearer(filepath.Join(a.backend.stateDir(), "gateway.key")); err == nil {
				a.copy(key)
			} else {
				a.detail("无法读取预览网关密钥", true)
			}
		}
	}
}

func (a *application) paintItem(info *drawItem) {
	id := int(info.controlID)
	if id == modelList {
		a.paintRow(info)
		return
	}
	if info.controlType == 3 { // ODT_COMBOBOX
		a.paintComboItem(info)
		return
	}
	if id == localStatus || id == remoteStatus {
		a.paintURL(info)
		return
	}
	if id == modelStatus || id == imageModelStatus {
		area := info.area
		user.NewProc("FillRect").Call(info.dc, pointer(&area), a.card)
		visual := a.statusVisual(id)
		a.drawStatusGlyph(info.dc, area, visual)
		area.Left += int32(a.px(12))
		if id == modelStatus && a.loadView.percent > 0 {
			bar := area
			bar.Top = bar.Bottom - int32(a.px(4))
			area.Bottom = bar.Top
			fillColor(info.dc, bar, rgb(42, 50, 68))
			bar.Right = bar.Left + int32(float64(bar.Right-bar.Left)*a.motion.value/100)
			color := rgb(59, 130, 246)
			if a.loadView.percent == 100 {
				color = greenColor
			} else if a.loadView.stage == "清理系统 RAM" {
				color = rgb(56, 189, 248)
			}
			fillColor(info.dc, bar, color)
		}
		caption := strings.TrimSpace(strings.TrimPrefix(controlValue(info.hwnd), "●"))
		drawStatusCaption(info.dc, info.hwnd, area, caption, visual)
		return
	}
	if id == advancedHelpID {
		a.paintAdvancedHelp(info)
		return
	}
	if d := a.panelFor(id); d != nil && d.paint(info) {
		return
	}
	if id >= resourceGraph && id < resourceGraph+resourceRows/2 {
		a.paintMiniGraph(info, (id-resourceGraph)*2)
		return
	}
	if id >= detailGraph && id < detailGraph+resourceRows {
		a.paintResourceGraph(info, id-detailGraph)
		return
	}
	if id == eventStrip {
		a.paintTimeline(info)
		return
	}
	a.paintButton(info)
}

func (a *application) paintBackground(dc uintptr) {
	paint := func(x, y, w, h int) {
		r := rect{int32(a.px(x)), int32(a.px(y)), int32(a.px(x + w)), int32(a.px(y + h))}
		roundBox(dc, r, a.px(16), cardColor, cardEdge)
	}
	bounds := rect{}
	getClientRect.Call(a.hwnd, uintptr(unsafe.Pointer(&bounds)))
	fillRect.Call(dc, uintptr(unsafe.Pointer(&bounds)), a.background)
	left, bottom := int32(a.px(homeLeft)), int32(a.px(homeBottom))
	sidebar := rect{Right: left, Bottom: bounds.Bottom}
	statusBar := rect{Left: left, Top: bottom, Right: bounds.Right, Bottom: bounds.Bottom}
	fillRect.Call(dc, uintptr(unsafe.Pointer(&sidebar)), a.chrome)
	if a.brandIcon != 0 {
		size := uintptr(a.px(sidebarBrandIconSize))
		drawIconEx.Call(dc, uintptr(a.px(sidebarBrandIconLeft)), uintptr(a.px(sidebarBrandIconTop)),
			a.brandIcon, size, size, 0, 0, 3) // DI_NORMAL
	}
	fillRect.Call(dc, uintptr(unsafe.Pointer(&statusBar)), a.chrome)
	fillColor(dc, rect{left - 1, 0, left, bounds.Bottom}, dividerColor)
	fillColor(dc, rect{left, bottom, bounds.Right, bottom + 1}, dividerColor)
	switch a.page {
	case performancePage:
		paint(174, 10, 565, 488)
		for i := range resourceRows {
			x, y := detailCardOrigin(i)
			if i < 6 || !a.hardwareInfoVisible {
				height := 107
				if i >= 6 && a.resourceView.long {
					height = 65
				}
				paint(x, y, detailCardWidth, height)
			}
		}
	case gamePage, stripPage:
		paint(174, 10, 565, 488)
	case libraryPage:
		paint(172, 60, 568, 432)
	case enginePage:
		paint(172, 60, 568, 46)
		for i := range families {
			paint(184, engineCardTop+i*engineCardStride, 544, engineCardHeight)
		}
	case settingsPage:
		for _, r := range softwareCards {
			paint(172, r[0], 568, r[1]-r[0])
		}
	}
	if i := slices.Index(families, a.transfer.Engine); a.page == enginePage && i >= 0 {
		r := a.progressRect(i)
		fillRect.Call(dc, uintptr(unsafe.Pointer(&r)), a.input)
		r.Right = r.Left + (r.Right-r.Left)*int32(a.downloadProgress)/100
		accent := brush(launcherAccent)
		fillRect.Call(dc, uintptr(unsafe.Pointer(&r)), accent)
		deleteObject.Call(accent)
	}
}

func (a *application) progressRect(i int) rect {
	y := engineCardTop + i*engineCardStride
	return rect{int32(a.px(engineInfoLeft)), int32(a.px(y + 74)), int32(a.px(engineInfoRight)), int32(a.px(y + 79))}
}

func (a *application) invalidateProgress(engine string) {
	if i := slices.Index(families, engine); i >= 0 {
		r := a.progressRect(i)
		user.NewProc("InvalidateRect").Call(a.hwnd, pointer(&r), 1)
	}
}

func (a *application) colorControl(dc, hwnd uintptr, code uint32) uintptr {
	id, _, _ := getDlgCtrlID.Call(hwnd)
	fg, bg, background := textColor, cardColor, a.card
	switch id {
	case footer, sidebarBrandTitle:
		bg, background = chromeColor, a.chrome
	case homeCacheStatus, 220, 230, 232:
		bg, background = canvasColor, a.background
	case localStatus, remoteStatus:
		bg, background = slotColor, a.slot
	}
	switch id {
	case detailLabel + 3, resourceValue + 3:
		s := a.monitor.sample
		v, _ := memoryReading(s.vram, s.vramTotal)
		if id == detailLabel+3 && a.resourceView.pickRow == 3 && !a.resourceView.picked.at.IsZero() {
			v = a.resourceView.picked.reading
		}
		if v.valid && v.value >= 92 {
			fg = monitorColor(3, v)
		}
	case footer, lastReadyText:
		fg = mutedColor
	case 212, 213, homeCacheStatus, 223, 232, 234, sourceText:
		fg = secondaryColor
	case engineStatusID, engineStatusID + 1, engineStatusID + 2:
		fg = a.engineCardColor(int(id - engineStatusID))
	case enginePathID, enginePathID + 1, enginePathID + 2:
		fg = mutedColor
	}
	if id >= resourceName && id < resourceName+resourceRows {
		fg = mutedColor
	}
	panelInput := false
	if d := a.panelFor(int(id)); d != nil {
		local := int(id) - d.base
		panelInput = local == presetName || local == presetList || local >= fieldBase && local < fieldBase+len(d.fields)
	}
	if code == 0x0133 || code == 0x0134 || panelInput || id == nameEdit || id == ruleList || id == versionList || id == textChoice || id == engineChoice || id == imageChoice || id == comfyChoice || id == modeChoice {
		bg, background = controlColor, a.input
	}
	setTextColor.Call(dc, fg)
	setBkColor.Call(dc, bg)
	return background
}

func (a *application) startUITimers() {
	for _, timer := range launcherTimers {
		setWindowTimer.Call(a.hwnd, timer.id, timer.ms, 0)
	}
}

func (a *application) stopUITimers() {
	a.loadTimer(false)
	for _, timer := range launcherTimers {
		killWindowTimer.Call(a.hwnd, timer.id)
	}
}

func (a *application) suspendMoveUI() {
	if a.inSizeMove {
		return
	}
	a.taskMu.Lock()
	a.inSizeMove = true
	a.taskMu.Unlock()
	a.stopUITimers()
}

func (a *application) resumeMoveUI() {
	if !a.inSizeMove {
		return
	}
	a.taskMu.Lock()
	a.inSizeMove = false
	a.postTaskLocked()
	a.taskMu.Unlock()
	if !a.closing {
		a.startUITimers()
	}
}

var launcherWindowProc uintptr

func init() {
	launcherWindowProc = syscall.NewCallback(windowProc)
}

func windowProc(hwnd uintptr, code uint32, wp, lp uintptr) uintptr {
	a := app
	if a != nil && code == uint32(a.taskbar) && code != 0 {
		a.tray = false
		a.updateTray()
		if !a.tray && !a.closing && !a.panelShown() {
			bringToFront(hwnd)
		}
		return 0
	}
	switch code {
	case wmEnterSizeMove:
		a.suspendMoveUI()
		return 0
	case wmExitSizeMove:
		a.resumeMoveUI()
		return 0
	case wmMouseActivate:
		if a != nil && hwnd == a.hwnd && !a.closing &&
			lp&0xffff == htCaption && lp>>16&0xffff == wmNCLButtonDown {
			return 1 // MA_ACTIVATE: raise the inactive window and keep the press.
		}
	case wmMouseMove, wmLButtonUp, wmNCLButtonUp:
		if a.captionDrag.captured {
			if code == wmMouseMove {
				a.updateCaptionDrag(false)
			} else {
				a.endCaptionDrag(captionReleased)
			}
			return 0
		}
	case 0x0215: // WM_CAPTURECHANGED
		a.endCaptionDrag(captionCancelled)
	case 0x001f: // WM_CANCELMODE
		a.endCaptionDrag(captionCancelled)
		a.dismissAdvancedHelp()
	case 0x0005, 0x02e0: // WM_SIZE, WM_DPICHANGED
		a.dismissAdvancedHelp()
		if code == 5 && wp == 1 && a.tray && a.monitor.config().MinimizeTray {
			show.Call(hwnd, 0)
		}
	case 0x0006: // WM_ACTIVATE
		if wp&0xffff == 0 {
			a.endCaptionDrag(captionCancelled)
			a.dismissAdvancedHelp()
		}
	case 0x0218: // WM_POWERBROADCAST
		if wp == 4 || wp == 7 || wp == 18 {
			a.sampler.sensors.invalidate()
			a.sampler.sensors.apply(&a.monitor.sample, time.Now())
			a.resourceView.nextHost = time.Time{}
		}
	case 0x0002: // WM_DESTROY
		a.destroyed = true
		a.endCaptionDrag(captionAbandoned)
		a.hideOverlay()
		a.hideGameToast()
		a.removeTray(hwnd)
		a.stopUITimers()
		a.sampler.sensors.invalidate()
		// PDH may still be opening counters while the window is closing.
		go a.sampler.sensors.meter.close()
		user.NewProc("PostQuitMessage").Call(0)
		return 0
	case 0x0010: // WM_CLOSE
		a.endCaptionDrag(captionCancelled)
		a.dismissAdvancedHelp()
		if !a.closing {
			if a.tray {
				show.Call(hwnd, 0)
			} else {
				a.detail("系统托盘不可用 · 请使用左侧「退出 "+title+"」", false)
			}
		}
		return 0
	case 0x0014: // WM_ERASEBKGND
		// User32 can erase synchronously during a window move. Draw the
		// whole client background in the paint pass instead.
		return 1
	case 0x000f: // WM_PAINT
		var paint paintStruct
		dc, _, _ := beginPaint.Call(hwnd, uintptr(unsafe.Pointer(&paint)))
		a.paintBackground(dc)
		endPaint.Call(hwnd, uintptr(unsafe.Pointer(&paint)))
		return 0
	case 0x0318: // WM_PRINTCLIENT
		a.paintBackground(wp)
		return 0
	case 0x002b: // WM_DRAWITEM
		if lp != 0 {
			var info drawItem
			copyMemory.Call(uintptr(unsafe.Pointer(&info)), lp, unsafe.Sizeof(info))
			a.paintItem(&info)
		}
		return 1
	case 0x0111: // WM_COMMAND
		a.command(int(wp&0xffff), int((wp>>16)&0xffff))
		return 0
	case 0x0113: // WM_TIMER
		if wp == timerLoadFrame {
			a.animateLoad(time.Now())
			return 0
		}
		if wp == timerCaptionDrag {
			if a.captionDrag.timer {
				a.updateCaptionDrag(false)
			}
			return 0
		}
		// KillTimer does not remove an already queued WM_TIMER.
		if a.inSizeMove {
			return 0
		}
		a.taskMu.Lock()
		a.postTaskLocked()
		a.taskMu.Unlock()
		if a.closing {
			return 0
		}
		switch wp {
		case timerResources:
			if a.page == gamePage && a.panelShown() {
				a.renderGameStatus()
			}
			a.pollResources()
		case timerStatus:
			a.wakeUI()
			a.observeMonitorEvents(time.Now())
			a.updateTray()
			if monitor := a.pendingGameToast; monitor != 0 {
				a.pendingGameToast = 0
				a.showGameToast(monitor)
			}
			if a.monitor.config().Overlay || a.monitor.overlay != 0 {
				a.updateOverlay()
			}
			if a.page == homePage && a.panelShown() {
				a.renderImageStatus()
			}
			a.pollGateway()
		case timerObservation:
			a.textPanel.receiveObservation()
			a.imagePanel.receiveObservation()
			a.textPanel.refreshObservation()
			a.imagePanel.refreshObservation()
		case timerModel:
			a.poll()
		}
		return 0
	case 0x020a: // WM_MOUSEWHEEL with focus outside the viewport.
		if a.homeWheel(wp, lp) {
			return 0
		}
	case 0x0133, 0x0134, 0x0138: // Edit, list box and static colors.
		return a.colorControl(wp, lp, code)
	case msgTray:
		a.trayCallback(wp, lp)
		return 0
	case msgTask:
		if apply := a.takeTask(); apply != nil {
			apply()
		}
		return 0
	case msgGameEntry:
		if a.inSizeMove {
			a.pendingGameToast = wp
		} else {
			a.pendingGameToast = 0
			a.showGameToast(wp)
		}
		return 0
	}
	r, _, _ := defWindowProc.Call(hwnd, uintptr(code), wp, lp)
	return r
}
