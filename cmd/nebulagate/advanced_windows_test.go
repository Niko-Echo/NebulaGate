package main

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

const miaomiaoTextModel = "qwen4-35b-a3b-custom-qwen4-uncensored-xl-miaomiao-neural-mtp"

func TestAdvancedTextCapabilities(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		config string
		want   bool
	}{
		{`{"model_name":"custom","gpu":0,"args":["--ple-gguf","weights","--mtp","draft"]}`, true},
		{`{"model_name":"custom","args":["--mtp=draft","--ple-gguf=weights"]}`, true},
		{`{"model_name":"custom","gpu":1,"args":["--mtp=draft","--ple-gguf=weights"]}`, true},
		{`{"model_name":"custom","gpu":-1,"args":["--mtp=draft","--ple-gguf=weights"]}`, false},
		{`{"model_name":"custom","args":["--mtp","--ple-gguf","weights"]}`, false},
		{`{"model_name":"custom","args":["--mtp=draft","--ple-gguf=weights","--draft-model=other"]}`, false},
		{`{"model_name":"custom","args":["--ple-gguf","weights"]}`, false},
		{`{"model_name":"","args":["--mtp=draft","--ple-gguf=weights"]}`, false},
	} {
		m := model{Source: fixtureFile(t, dir, "config.json", tc.config), Engine: "strata", Version: "0.1.77"}
		if supportedText(m) != tc.want {
			t.Error(tc.config)
		}
		m.Engine = "basalt"
		if supportedText(m) {
			t.Fatal("Strata settings offered for another engine")
		}
	}
}

func TestAdvancedBridgeCheck(t *testing.T) {
	local := filepath.Join(os.Getenv("LOCALAPPDATA"), "Strata")
	m := model{Source: filepath.Join(local, "install", "strata-"+miaomiaoTextModel+".json"), Name: miaomiaoTextModel, Engine: "strata", Version: "0.1.74"}
	root := filepath.Join(local, "components", "shapes", "q4_lite", "engine", "0.1.74-windows-x86_64-cuda-cuda13")
	if !regular(m.Source) || !regular(`E:\Strata\control\python\python.exe`) || identifyStrata(root) != m.Version {
		t.Skip("local Control fixture absent")
	}
	dir := t.TempDir()
	b := backend{home: dir, script: filepath.Join(dir, "bridge", "launcher.py"), python: `E:\Strata\control\python\python.exe`, control: `E:\Strata\control`}
	d := advancedPanel{app: &application{backend: b}, binding: m, engine: installation{Root: root, Engine: m.Engine, Version: m.Version}, profile: profile{Custom: map[string]settings{}, Applied: presetValues(false, "图文共存")}}
	if _, err := d.apply(false); err != nil {
		t.Fatal(err)
	}
	if _, err := b.modelAction("check", m, d.engine); err != nil {
		t.Fatal(err)
	}
	if regular(filepath.Join(b.stateDir(), "last-ready.json")) || regular(filepath.Join(b.stateDir(), "active.json")) {
		t.Fatal("check created run")
	}
}

func TestAdvancedProfiles(t *testing.T) {
	dir := t.TempDir()
	for _, image := range []bool{false, true} {
		m := model{Source: `E:\a.json`, Engine: "strata", Version: "0.1.74"}
		if image {
			m = waiBinding
		}
		p, err := loadProfile(dir, m)
		if err != nil || p.Applied != nil {
			t.Fatal("default override")
		}
		for _, name := range builtins {
			v := presetValues(image, name)
			if err := v.validate(image); err != nil {
				t.Fatal(name, err)
			}
			for key := range v {
				bad := maps.Clone(v)
				bad[key] = "\x00"
				if bad.validate(image) == nil {
					t.Fatal(key)
				}
			}
		}
		v := presetValues(image, builtins[1])
		p, err = p.edit("", "草稿", v)
		if err != nil || p.save(dir, m) != nil {
			t.Fatal(err)
		}
		p, err = loadProfile(dir, m)
		if err != nil || p.Applied != nil || !maps.Equal(p.Custom["草稿"], v) {
			t.Fatal("save applied draft")
		}
		p, err = p.edit("草稿", "工作", p.Custom["草稿"])
		if err != nil || p.Custom["草稿"] != nil || !maps.Equal(p.Custom["工作"], v) {
			t.Fatal("rename")
		}
		p.Applied = v
		p, err = p.edit("工作", "", nil)
		if err != nil || len(p.Custom) != 0 || p.save(dir, m) != nil {
			t.Fatal("delete")
		}
		p, err = loadProfile(dir, m)
		if err != nil || !maps.Equal(p.Applied, v) {
			t.Fatal("apply")
		}
		m.Version += "1"
		if p, _ := loadProfile(dir, m); p.Applied != nil {
			t.Fatal("version leak")
		}
	}
	if regular(filepath.Join(dir, "last-ready.json")) {
		t.Fatal("ready touched")
	}
}

func TestAdvancedWorkflow(t *testing.T) {
	dir := t.TempDir()
	c := homeChoices{Schema: 1, WAI: true, Portable: true, Mode: autoMode}
	if err := c.save(dir); err != nil {
		t.Fatal(err)
	}
	v := presetValues(true, "长篇创作")
	v["width"], v["height"], v["positive"], v["negative"], v["comfy"], v["seed"], v["cfg"] = "1024", "960", "light", "blur", "2", "42", "6.5"
	p := profile{Applied: v, Custom: map[string]settings{}}
	if err := p.save(dir, waiBinding); err != nil {
		t.Fatal(err)
	}
	req, _, ok := toolInput([]byte(`{"prompt":"lake","negative":"fog"}`))
	if !ok {
		t.Fatal("input")
	}
	job, err := createImageJob(dir, req)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := loadImageConfig(dir)
	if err != nil {
		t.Fatal(err)
	}
	args := comfyArgs(cfg)
	for _, flag := range []string{"--reserve-vram", "--vram-headroom"} {
		i := slices.Index(args, flag)
		if i < 0 || args[i+1] != "2" {
			t.Fatal(args)
		}
	}
	req, _, _ = toolInput([]byte(`{"prompt":"lake","width":800,"height":800,"seed":0}`))
	explicit, e := validateImageRequest(cfg, req)
	if e != nil || explicit.Width != 800 || explicit.Height != 800 || explicit.Seed != 0 {
		t.Fatal("request overrides", e)
	}
	v["steps"] = "12"
	if err = p.save(dir, waiBinding); err != nil {
		t.Fatal(err)
	}
	job, err = readImageJob(dir, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	tpl, err := cfg.template(waiID)
	if err != nil {
		t.Fatal(err)
	}
	graph := applyImageFields(tpl, job)
	k := graph["5"].Inputs
	if k["steps"] != 32 || k["cfg"] != 6.5 || k["seed"] != int64(42) || k["sampler_name"] != "dpmpp_2m" || k["scheduler"] != "karras" ||
		graph["4"].Inputs["width"] != 1024 || graph["4"].Inputs["height"] != 960 || graph["2"].Inputs["text"] != waiQualityPrefix+", light, lake" ||
		graph["3"].Inputs["text"] != "blur, fog, "+waiBaseNegative {
		t.Fatal(graph)
	}
	if publicJob(job).Advanced != nil {
		t.Fatal("leaked settings")
	}
	v["width"], v["height"] = "2048", "2048"
	if err := v.validate(true); err != nil {
		t.Fatal(err)
	}
	v["height"] = "2056"
	if v.validate(true) == nil {
		t.Fatal("pixel budget")
	}
}

func TestAdvancedThinkingAndBusy(t *testing.T) {
	for _, s := range []string{`{"reasoning_effort":"low"}`, `{"chat_template_kwargs":{"enable_thinking":true}}`, `{"thinking":false}`, `{"a":1,"a":2}`} {
		if string(setThinking([]byte(s), "关")) != s {
			t.Fatal(s)
		}
	}
	var req struct {
		KW map[string]bool `json:"chat_template_kwargs"`
	}
	if json.Unmarshal(setThinking([]byte(`{"chat_template_kwargs":{"keep":true}}`), "关"), &req) != nil || len(req.KW) != 2 || req.KW["enable_thinking"] || !req.KW["keep"] {
		t.Fatal(req)
	}
	d := advancedPanel{app: &application{}, image: true}
	slots.requests.RLock()
	_, err := d.apply(true)
	slots.requests.RUnlock()
	if err != errAdvancedBusy {
		t.Fatal(err)
	}
	slots.owner.Lock()
	_, err = d.apply(true)
	slots.owner.Unlock()
	if err != errAdvancedBusy {
		t.Fatal(err)
	}
	s := &imageSupervisor{app: d.app, ctx: context.Background(), gameBusy: func() bool { return true }}
	if advancedIdle(s) {
		t.Fatal("game guard")
	}
	s.pending = &recovery{}
	s.gameBusy = func() bool { return false }
	if advancedIdle(s) {
		t.Fatal("pending recovery")
	}
}

func TestAdvancedNativeControls(t *testing.T) {
	for _, dpi := range []int{96, 120, 144} {
		t.Run(strconv.Itoa(dpi), func(t *testing.T) { testInlineAdvanced(t, dpi) })
	}
}

func usePrivateDesktop(t testing.TB) {
	t.Helper()
	runtime.LockOSThread()
	t.Cleanup(runtime.UnlockOSThread)
	// User32 excludes invisible ancestors from keyboard traversal. Use a
	// private non-input desktop; never switch the interactive desktop.
	tid, _, _ := kernel.NewProc("GetCurrentThreadId").Call()
	old, _, _ := user.NewProc("GetThreadDesktop").Call(tid)
	name, _ := newImageID()
	desk, _, e := user.NewProc("CreateDesktopW").Call(str(name), 0, 0, 0, 0x1ff, 0)
	if desk == 0 {
		t.Fatal(e)
	}
	t.Cleanup(func() { user.NewProc("CloseDesktop").Call(desk) })
	if ok, _, e := user.NewProc("SetThreadDesktop").Call(desk); ok == 0 {
		t.Fatal(e)
	}
	t.Cleanup(func() { user.NewProc("SetThreadDesktop").Call(old) })
}

func testInlineAdvanced(t *testing.T, dpi int) {
	usePrivateDesktop(t)
	dir := t.TempDir()
	m := model{Source: filepath.Join(dir, "model.json"), Name: miaomiaoTextModel, Engine: "strata", Version: "0.1.74"}
	if err := os.WriteFile(m.Source, []byte(`{"model_name":"`+miaomiaoTextModel+`","gpu":0,"args":["--mtp","draft.gguf","--ple-gguf","model.gguf"]}`), 0600); err != nil {
		t.Fatal(err)
	}
	choices := homeChoices{Schema: 1, Source: m.Source, Engine: m.Engine, Version: m.Version, WAI: true, Portable: true, Mode: autoMode}
	a := application{dpi: dpi, controls: map[int]control{}, page: homePage,
		backend: backend{script: filepath.Join(dir, "launcher.py")}, choices: choices, library: library{Models: []model{m}},
		engines: []installation{{Engine: m.Engine, Version: m.Version, Root: dir}}, polling: true, pollingGateway: true, sampling: true}
	a.imageWorker = &imageSupervisor{app: &a, ctx: context.Background(), gameBusy: func() bool { return false }}
	if err := choices.save(a.backend.stateDir()); err != nil {
		t.Fatal(err)
	}
	previous := app
	app = &a
	defer func() { app = previous }()
	a.instance, _, _ = kernel.NewProc("GetModuleHandleW").Call(0)
	fixture := "AdvancedControlsFixture"
	wc := windowClass{name: utf16(fixture), instance: a.instance, procedure: advancedFixtureProc}
	wc.size = uint32(unsafe.Sizeof(wc))
	if ok, _, err := user.NewProc("RegisterClassExW").Call(pointer(&wc)); ok == 0 && err != syscall.Errno(1410) {
		t.Fatal(err)
	}
	client := rect{Right: int32(a.px(760)), Bottom: int32(a.px(540))}
	adjustClientRect(&client, windowStyle, 0)
	h, _, err := createWindow.Call(0, str(fixture), str("fixture"), windowStyle, 0, 0,
		uintptr(client.Right-client.Left), uintptr(client.Bottom-client.Top), 0, 0, a.instance, 0)
	if h == 0 {
		t.Fatal(err)
	}
	a.hwnd = h
	a.createStyle()
	defer a.deleteStyle()
	defer user.NewProc("DestroyWindow").Call(a.hwnd)
	if err := a.buildControls(); err != nil {
		t.Fatal(err)
	}
	a.navigate(homePage)
	if v, _, _ := user.NewProc("IsWindowVisible").Call(h); v != 0 {
		t.Fatal("startup navigation showed the launcher")
	}
	show.Call(h, 5)
	bounds := func(h uintptr) (r rect) { user.NewProc("GetWindowRect").Call(h, pointer(&r)); return }
	home := func(id int) rect { return bounds(a.controls[id].handle) }
	testSidebarBrand(t, &a, bounds)
	if home(textAdvanced).Right != home(imageAdvanced).Right || home(textAdvanced).Right != home(stopModel).Right ||
		home(textAdvanced).Left <= home(quickClean).Right || home(textAdvanced).Top != home(quickClean).Top ||
		home(imageAdvanced).Left <= home(imageModelStatus).Right || home(imageAdvanced).Top <= home(modeChoice).Bottom ||
		home(imageModelStatus).Bottom >= home(resourceName).Top {
		t.Fatal("home row alignment or overlap", dpi)
	}
	testBusyUnloadClick(t, &a)
	testLauncherCombos(t, &a)
	testLauncherMove(t, &a)
	for _, rate := range []dragRate{drag125, drag250, drag500} {
		a.dragRate = rate
		testCapturedCaptionDrag(t, &a)
	}
	a.dragRate = drag125
	if dpi == 96 {
		testCaptionActivation(t, &a)
		testCaptionDockRelease(t, &a)
		// Stay on the window-owning thread; t.Run starts another goroutine.
		testBusyNativeMove(t, &a)
	}
	testMonitorPlots(t, &a)
	testLauncherButtons(t, &a)
	testLauncherButtonPaint(t, &a)
	click := func(h uintptr) { send.Call(h, 0xf5, 0, 0) }
	visible := func(h uintptr) bool {
		v, _, _ := user.NewProc("IsWindowVisible").Call(h)
		return v != 0
	}
	textToggle, imageToggle := a.controls[textAdvanced].handle, a.controls[imageAdvanced].handle
	text, image := &a.textPanel, &a.imagePanel
	if visible(text.handles[presetList]) || visible(image.handles[presetList]) {
		t.Fatal("panels must start collapsed")
	}
	sidebar, footerBounds, resources, gateway := home(navHome), home(footer), home(resourceName), home(gatewayToggle)
	testMonitorHits(t, &a, bounds)
	click(textToggle)
	if !visible(text.handles[presetList]) || visible(image.handles[presetList]) || a.page != homePage ||
		home(resourceName).Top-resources.Top != int32(a.px(resourceTop+text.height+7)-a.px(resourceTop+7)) {
		t.Fatal("text expansion must shift the following content only")
	}
	a.focusHome(imageToggle)
	click(imageToggle)
	a.scrollHomeTo(0)
	if !visible(text.handles[presetList]) || !visible(image.handles[presetList]) ||
		home(gatewayToggle).Top-gateway.Top != int32(a.px(gatewayTop+110+text.height+image.height)-a.px(gatewayTop+110)) {
		t.Fatal("image expansion must shift the gateway without collapsing text")
	}
	if popup, _, _ := user.NewProc("GetLastActivePopup").Call(h); popup != h {
		t.Fatal("advanced opened a top-level window")
	}
	testPageRedraw(t, &a, visible)
	view := bounds(a.homeView)
	wheelPoint := uintptr(uint16(view.Left+20)) | uintptr(uint16(view.Top+20))<<16
	wheelDown := int16(-120)
	send.Call(a.homeView, 0x20a, uintptr(uint16(wheelDown))<<16, wheelPoint)
	if a.homeOffset == 0 || home(navHome) != sidebar || home(footer) != footerBounds {
		t.Fatal("wheel must scroll only Home content")
	}
	before := a.homeOffset
	a.dispatchMessage(&message{hwnd: imageToggle, code: 0x100, wparam: 0x22}) // Page Down
	if a.homeOffset <= before {
		t.Fatal("Page Down did not scroll")
	}
	a.dispatchMessage(&message{hwnd: imageToggle, code: 0x100, wparam: 0x21}) // Page Up
	if a.homeOffset != before {
		t.Fatal("Page Up did not scroll back")
	}
	a.scrollHomeTo(0)
	user.NewProc("SetFocus").Call(text.handles[reloadDraft])
	a.dispatchMessage(&message{hwnd: text.handles[reloadDraft], code: 0x100, wparam: 9}) // Tab to image model
	if focus, _, _ := user.NewProc("GetFocus").Call(); focus != a.controls[imageChoice].handle ||
		home(imageChoice).Bottom > view.Bottom {
		t.Fatal("Tab did not bring the next control into the viewport")
	}
	for _, d := range []*advancedPanel{text, image} {
		if err := d.values().validate(d.image); err != nil {
			t.Fatal(d.values(), err)
		}
		toggle := textToggle
		if d.image {
			toggle = imageToggle
		}
		seen := map[string]bool{}
		if d.height != 119+(len(d.fields)+1)/2*28 {
			t.Fatal("reserved space for removed advanced help")
		}
		for i, f := range d.fields {
			info := d.handles[infoBase+i]
			field := d.handles[fieldBase+i]
			if seen[f.help] || !strings.Contains(f.help, "例：") || strings.Contains(f.label+f.help, "词元") ||
				strings.Contains(f.label+f.help, "词原") {
				t.Fatal(f)
			}
			seen[f.help] = true
			if next, _, _ := user.NewProc("GetNextDlgTabItem").Call(a.homeView, info, 0); next != field {
				got, _, _ := user.NewProc("GetDlgCtrlID").Call(next)
				t.Fatal("forward tab", dpi, f.key, got, info, next, field)
			}
			if prev, _, _ := user.NewProc("GetNextDlgTabItem").Call(a.homeView, field, 1); prev != info {
				t.Fatal("backward tab", dpi, f.key)
			}
			a.focusHome(info)
			a.dispatchMessage(&message{hwnd: info, code: 0x100, wparam: 32, lparam: 1})
			a.dispatchMessage(&message{hwnd: info, code: 0x101, wparam: 32, lparam: 0xc0000001})
			if text := controlValue(a.helpView); !visible(a.helpView) || a.helpPanel != d || a.helpIndex != i ||
				!strings.Contains(text, f.help) || !strings.Contains(text, parameterCaptions[d.status[i].state]) ||
				!strings.Contains(text, "实际／最近确认") || !strings.Contains(text, "草稿／待生效") ||
				!strings.Contains(controlValue(info), f.label+"说明") {
				t.Fatal("space", dpi, f.key, text)
			}
			assertResourceTextFits(t, d.handles[labelBase+i], a.font, f.label)
			help := bounds(a.helpView)
			for j := i &^ 1; j < min((i&^1)+2, len(d.fields)); j++ {
				for _, base := range []int{labelBase, infoBase, fieldBase} {
					row := bounds(d.handles[base+j])
					if help.Top < row.Bottom && help.Bottom > row.Top {
						t.Fatal("popover overlaps the current row", dpi, f.key, help, row)
					}
				}
			}
			if help.Left < view.Left || help.Right > view.Right || help.Top < view.Top || help.Bottom > view.Bottom ||
				a.helpView != firstChild(a.homeView) {
				t.Fatal("popover escaped the viewport or was not raised", dpi, f.key, help, view)
			}
			pad := int32(a.px(10))
			r := rect{Right: help.Right - help.Left - 2*pad}
			dc, _, _ := user.NewProc("GetDC").Call(a.helpView)
			old, _, _ := gdi.NewProc("SelectObject").Call(dc, a.font)
			user.NewProc("DrawTextW").Call(dc, str(controlValue(a.helpView)), ^uintptr(0), pointer(&r), helpDrawFlags|0x400)
			gdi.NewProc("SelectObject").Call(dc, old)
			user.NewProc("ReleaseDC").Call(a.helpView, dc)
			if r.Bottom > help.Bottom-help.Top-2*pad || r.Right > help.Right-help.Left-2*pad {
				t.Fatal("help clipping", dpi, f.key, r, help)
			}
		}
		a.dismissAdvancedHelp()
		testAdvancedPaint(t, d)
		index := slices.IndexFunc(d.fields, func(f parameter) bool { return f.choices == "" })
		f := d.fields[index]
		info := d.handles[infoBase+index]
		field := d.handles[fieldBase+index]
		a.focusHome(info)
		send.Call(info, 0xf5, 0, 0)
		setText.Call(field, str("错误"))
		if d.status[index].state != failedParameter || !strings.Contains(controlValue(a.helpView), "请修改") {
			t.Fatal("editing did not refresh the clicked status", dpi, f.key)
		}
		setText.Call(field, str(f.initial))
		d.observation = make(chan advancedObserved, 1)
		d.observation <- advancedObserved{fields: map[string]fieldObservation{
			f.key: {Actual: f.initial, Target: f.initial, Known: true, Note: "离线观察"},
		}}
		send.Call(a.homeView, advancedObservation, 0, 0)
		if d.status[index].state != activeParameter || !strings.Contains(controlValue(a.helpView), "离线观察") {
			t.Fatal("new runtime evidence did not refresh the clicked status", dpi, f.key)
		}
		send.Call(d.handles[presetList], 0x14e, 2, 0)
		send.Call(a.homeView, 0x111, 1<<16|uintptr(d.base+presetList), d.handles[presetList])
		if !maps.Equal(d.values(), presetValues(d.image, "极致速度")) || d.reset {
			t.Fatal("preset selection")
		}
		send.Call(d.handles[resetDraft], 0xf5, 0, 0)
		if !maps.Equal(d.values(), presetValues(d.image, "")) || !d.reset {
			t.Fatal("reset")
		}
		for id, handle := range d.handles {
			r := bounds(handle)
			top := bounds(toggle).Bottom
			bottom := home(imageChoice).Top
			if d.image {
				bottom = home(resourceName).Top
			}
			if handle == 0 || r.Left < view.Left || r.Right > view.Right || r.Top < top || r.Bottom >= bottom {
				t.Fatal("bounds", dpi, id, r)
			}
			for other, h2 := range d.handles {
				q := bounds(h2)
				if other > id && r.Right > q.Left && r.Left < q.Right && r.Top < q.Bottom && r.Bottom > q.Top {
					t.Fatal("overlap", dpi, id, other, r, q)
				}
			}
		}
		setText.Call(field, str("未保存"))
		setText.Call(d.handles[presetName], str("草稿"))
		a.focusHome(toggle)
		click(toggle)
		if visible(field) || (!d.image && !visible(image.handles[presetList])) || (d.image && !visible(text.handles[presetList])) {
			t.Fatal("collapse must hide only its own section")
		}
		click(toggle)
		if !visible(field) || controlValue(field) != "未保存" || controlValue(d.handles[presetName]) != "草稿" || d.status[index].state != failedParameter {
			t.Fatal("collapse discarded the draft")
		}
		setText.Call(field, str(f.initial))
	}
	resident := text.handles[fieldBase+slices.IndexFunc(text.fields, func(f parameter) bool { return f.key == "resident" })]
	send.Call(resident, 0x14e, 0, 0)
	if text.values()["resident"] != "20480" || text.values().validate(false) != nil {
		t.Fatal("20480 must remain selectable and valid")
	}
	setText.Call(image.handles[presetName], str("离线预设"))
	click(image.handles[savePreset])
	if image.selected() != "离线预设" {
		t.Fatal("save preset button")
	}
	for _, id := range []int{applyDraft, reloadDraft} {
		h := image.handles[id]
		a.revealHome(h)
		mouse := launcherButtonMouse(t, &a, h)
		mouse(0x0201)
		mouse(0x0202)
		if enabled, _, _ := user.NewProc("IsWindowEnabled").Call(h); enabled != 0 || !a.busy || !image.applying {
			t.Fatal("apply/reload did not enter its busy guard", id)
		}
		mouse(0x0203)
		mouse(0x0202)
		deadline := time.After(5 * time.Second)
		for a.busy {
			task := waitLauncherTask(&a, deadline)
			if task == nil {
				t.Fatal("apply/reload did not finish", id)
			}
			task()
		}
		p, err := loadProfile(a.backend.stateDir(), waiBinding)
		if err != nil || !maps.Equal(p.Applied, image.values()) {
			t.Fatal("apply/reload did not save the fixture", id, err)
		}
		want := "已应用"
		if id == reloadDraft {
			want = "已重载图片配置"
		}
		if note := controlValue(a.controls[footer].handle); !strings.Contains(note, want) {
			t.Fatal("missing footer feedback", id, note)
		}
	}
	testAdvancedHelpDismissal(t, &a, bounds, visible)
	testMonitorControls(t, &a, bounds)
	send.Call(a.homeView, 0x115, 7, 0) // SB_BOTTOM
	if note := home(homeCacheStatus); note.Bottom > view.Bottom || note.Top < view.Top {
		t.Fatal("scrollbar cannot reach the bottom of Home", note, view)
	}
	a.focusHome(imageToggle)
	click(imageToggle)
	a.focusHome(textToggle)
	click(textToggle)
	send.Call(a.homeView, 0x115, 6, 0) // SB_TOP
	if a.homeOffset != 0 || home(resourceName) != resources || home(gatewayToggle) != gateway ||
		visible(text.handles[presetList]) || visible(image.handles[presetList]) {
		t.Fatal("collapsing both panels did not restore the compact layout")
	}
	testRoundTwoControls(t, &a, dir)
}

func testSidebarBrand(t *testing.T, a *application, bounds func(uintptr) rect) {
	t.Helper()
	name := a.controls[sidebarBrandTitle].handle
	if controlValue(name) != "NebulaGate" {
		t.Fatal("missing sidebar brand title")
	}
	if subtitle, _, _ := user.NewProc("GetDlgItem").Call(a.hwnd, 201); subtitle != 0 {
		t.Fatal("former brand subtitle control still exists")
	}
	assertResourceTextFits(t, name, a.brandTitleFont, "NebulaGate")

	var clientOrigin point
	user.NewProc("ClientToScreen").Call(a.hwnd, pointer(&clientOrigin))
	nameRect := bounds(name)
	firstNav := bounds(a.controls[navHome].handle)
	size := int32(a.px(sidebarBrandIconSize))
	iconRight := clientOrigin.X + int32(a.px(sidebarBrandIconLeft)) + size
	iconTop := clientOrigin.Y + int32(a.px(sidebarBrandIconTop))
	centerOffset := 2*iconTop + size - nameRect.Top - nameRect.Bottom
	if nameRect.Left-iconRight < int32(a.px(8)-1) || centerOffset < -2 || centerOffset > 2 ||
		nameRect.Bottom > firstNav.Top || iconTop+size > firstNav.Top ||
		nameRect.Right > clientOrigin.X+int32(a.px(homeLeft)) {
		t.Fatalf("sidebar brand overlaps or is misaligned: name=%+v nav=%+v iconRight=%d centerOffset=%d",
			nameRect, firstNav, iconRight, centerOffset)
	}

	getIconInfo := user.NewProc("GetIconInfo")
	var iconInfo struct {
		isIcon                  int32
		xHotspot, yHotspot      uint32
		maskBitmap, colorBitmap uintptr
	}
	icon := a.brandIcon
	if icon == 0 {
		t.Fatal("sidebar icon did not load")
	}
	if ok, _, err := getIconInfo.Call(icon, pointer(&iconInfo)); ok == 0 {
		t.Fatal(err)
	}
	defer deleteObject.Call(iconInfo.maskBitmap)
	defer deleteObject.Call(iconInfo.colorBitmap)
	var bitmap struct {
		kind, width, height, widthBytes int32
		planes, bitsPerPixel            uint16
		bits                            uintptr
	}
	if ok, _, _ := gdi.NewProc("GetObjectW").Call(iconInfo.colorBitmap, unsafe.Sizeof(bitmap), pointer(&bitmap)); ok == 0 ||
		bitmap.width != size || bitmap.height != size {
		t.Fatalf("sidebar icon is %dx%d, want %dx%d", bitmap.width, bitmap.height, size, size)
	}
	t.Cleanup(func() {
		if ok, _, _ := getIconInfo.Call(icon, pointer(&iconInfo)); ok != 0 {
			deleteObject.Call(iconInfo.maskBitmap)
			deleteObject.Call(iconInfo.colorBitmap)
			t.Error("sidebar icon remained allocated after deleting the window style")
		}
	})
}

var fixtureRedrawTrace *[]uintptr

var advancedFixtureProc = syscall.NewCallback(func(hwnd uintptr, code uint32, wp, lp uintptr) uintptr {
	if code == 0x000b && fixtureRedrawTrace != nil {
		*fixtureRedrawTrace = append(*fixtureRedrawTrace, wp)
	}
	if code == 0x0002 { // The fixture has no application message loop to quit.
		return 0
	}
	return windowProc(hwnd, code, wp, lp)
})

func testPageRedraw(t *testing.T, a *application, visible func(uintptr) bool) {
	t.Helper()
	var trace []uintptr
	fixtureRedrawTrace = &trace
	defer func() { fixtureRedrawTrace = nil }()
	for _, h := range []uintptr{a.hwnd, a.homeView} {
		style, _, _ := user.NewProc("GetWindowLongW").Call(h, ^uintptr(15))
		if style&0x02000000 == 0 {
			t.Fatal("missing WS_CLIPCHILDREN")
		}
	}
	offset := a.homeOffset
	user.NewProc("SetFocus").Call(a.imagePanel.handles[presetList])
	for _, expanded := range []bool{false, true} {
		trace = trace[:0]
		a.toggleAdvanced(imageAdvanced)
		focus, _, _ := user.NewProc("GetFocus").Call()
		if len(trace) != 2 || trace[0] != 0 || trace[1] != 1 || focus != a.controls[imageAdvanced].handle ||
			visible(a.imagePanel.handles[presetList]) != expanded || !visible(a.textPanel.handles[presetList]) {
			t.Fatalf("advanced expanded=%v: redraw %v focus %x", expanded, trace, focus)
		}
	}
	a.scrollHomeTo(offset)
	user.NewProc("SetFocus").Call(a.textPanel.handles[presetList])
	for i := range 3 {
		for _, page := range []int{libraryPage, enginePage, settingsPage, performancePage, gamePage, performancePage, stripPage, homePage} {
			trace = trace[:0]
			user.NewProc("ValidateRect").Call(a.hwnd, 0)
			user.NewProc("ValidateRect").Call(a.controls[navHome].handle, 0)
			a.navigate(page)
			if len(trace) != 2 || trace[0] != 0 || trace[1] != 1 || !visible(a.hwnd) || a.batchingPage {
				t.Fatalf("page %d: unbalanced redraw %v", page, trace)
			}
			for _, h := range []uintptr{a.hwnd, a.controls[navHome].handle} {
				if dirty, _, _ := user.NewProc("GetUpdateRect").Call(h, 0, 0); dirty == 0 {
					t.Fatalf("page %d: no final invalidation for %x", page, h)
				}
			}
			if focus, _, _ := user.NewProc("GetFocus").Call(); focus != a.controls[navLibrary].handle {
				t.Fatalf("page %d: lost sidebar focus: %x", page, focus)
			}
			for id, c := range a.controls {
				want := c.page == 0 || c.page == page
				switch id {
				case cpuInfo, gpuInfo, weightInfo, 471, gameInfo:
					want = false
				case eventStrip, eventCaption, peakButton, peakButton + 1, peakButton + 2:
					want = page == performancePage && a.resourceView.long && !a.hardwareInfoVisible
				}
				if visible(c.handle) != want {
					t.Fatalf("round %d page %d control %d: want visible=%v", i, page, id, want)
				}
			}
			user.NewProc("UpdateWindow").Call(a.hwnd)
		}
	}
	show.Call(a.hwnd, 0)
	trace = trace[:0]
	for _, page := range []int{performancePage, libraryPage, homePage} {
		a.navigate(page)
		if visible(a.hwnd) || len(trace) != 0 {
			t.Fatalf("tray navigation page %d changed visibility: %v", page, trace)
		}
	}
	show.Call(a.hwnd, 5)
	if !visible(a.textPanel.handles[presetList]) || !visible(a.imagePanel.handles[presetList]) ||
		visible(a.controls[modelList].handle) || a.homeOffset != offset {
		t.Fatal("tray restore lost advanced layout")
	}
}

func firstChild(h uintptr) uintptr {
	child, _, _ := user.NewProc("GetWindow").Call(h, 5) // GW_CHILD
	return child
}

func testAdvancedHelpDismissal(t *testing.T, a *application, bounds func(uintptr) rect, visible func(uintptr) bool) {
	t.Helper()
	text, image := &a.textPanel, &a.imagePanel
	icon := text.handles[infoBase]
	open := func() {
		t.Helper()
		a.dismissAdvancedHelp()
		a.focusHome(icon)
		a.dispatchMessage(&message{hwnd: icon, code: 0x100, wparam: 13})
		if !visible(a.helpView) {
			t.Fatal("Enter did not open help")
		}
	}
	closed := func(action string) {
		t.Helper()
		if a.helpPanel != nil || visible(a.helpView) {
			t.Fatal(action, "did not dismiss help")
		}
	}
	mouse := func(h uintptr, code uint32, x, y int32) {
		a.dispatchMessage(&message{hwnd: h, code: code, wparam: boolWord(code == 0x201 || code == 0x203), lparam: uintptr(uint16(x)) | uintptr(uint16(y))<<16})
	}
	click := func(h uintptr) {
		r := bounds(h)
		mouse(h, 0x201, (r.Right-r.Left)/2, (r.Bottom-r.Top)/2)
		mouse(h, 0x202, (r.Right-r.Left)/2, (r.Bottom-r.Top)/2)
	}
	a.scrollHomeTo(a.homeOffset + int(bounds(icon).Top-bounds(a.homeView).Top) - a.px(1))
	open()
	var view rect
	user.NewProc("GetClientRect").Call(a.homeView, pointer(&view))
	user.NewProc("MapWindowPoints").Call(a.homeView, 0, pointer(&view), 2)
	margin := int32(a.px(6))
	if p := bounds(a.helpView); p.Top <= bounds(icon).Bottom || p.Left != view.Left+margin {
		t.Fatal("near top/left the popover should open below and clamp left", p, view)
	}
	click(icon)
	closed("same icon")
	for n := 0; n < 3; n++ {
		click(icon)
		if !visible(a.helpView) {
			t.Fatal("first click did not open help")
		}
		r := bounds(icon)
		x, y := (r.Right-r.Left)/2, (r.Bottom-r.Top)/2
		mouse(icon, 0x203, x, y)
		mouse(icon, 0x202, x, y)
		closed("rapid second click")
	}
	open()
	other := text.handles[infoBase+1]
	click(other)
	if !visible(a.helpView) || a.helpIndex != 1 || bounds(a.helpView).Right != view.Right-margin {
		t.Fatal("other icon did not switch or clamp right", bounds(a.helpView), view)
	}
	a.dispatchMessage(&message{hwnd: other, code: 0x100, wparam: 0x1b})
	closed("Escape")
	if focus, _, _ := user.NewProc("GetFocus").Call(); focus != other {
		t.Fatal("Escape moved focus off the icon")
	}
	open()
	combo := text.handles[fieldBase+2] // The next row is covered by help.
	r := bounds(combo)
	x, y := r.Right-int32(a.px(7)), (r.Top+r.Bottom)/2
	p := bounds(a.helpView)
	if x < p.Left || x >= p.Right || y < p.Top || y >= p.Bottom {
		t.Fatal("combo arrow must be covered in the fixture", p, r)
	}
	screenPoint := uintptr(uint32(x)) | uintptr(uint32(y))<<32
	target, _, _ := user.NewProc("WindowFromPoint").Call(screenPoint)
	if target != combo {
		t.Fatalf("covered combo arrow hit HWND %#x, want %#x", target, combo)
	}
	mouse(target, 0x201, x-r.Left, y-r.Top)
	mouse(target, 0x202, x-r.Left, y-r.Top)
	closed("combo click")
	if dropped, _, _ := send.Call(combo, 0x157, 0, 0); dropped == 0 {
		t.Fatal("combo did not receive the first click")
	}
	send.Call(combo, 0x14f, 0, 0) // CB_SHOWDROPDOWN
	open()
	click(a.homeView)
	closed("blank area")
	open()
	a.dispatchMessage(&message{hwnd: icon, code: 0x100, wparam: 9})
	closed("Tab")
	open()
	send.Call(a.homeView, 0x115, 0, 0)
	closed("scrollbar")
	open()
	wheelPoint := uintptr(uint16(view.Left+20)) | uintptr(uint16(view.Top+20))<<16
	send.Call(a.homeView, 0x20a, 120<<16, wheelPoint)
	closed("wheel")

	icon = image.handles[infoBase+12]
	a.scrollHomeTo(a.homeOffset + int(bounds(icon).Bottom-view.Bottom) + a.px(1))
	open()
	if p := bounds(a.helpView); p.Bottom >= bounds(icon).Top || p.Top < view.Top+margin {
		t.Fatal("near the bottom the popover should open above", p, view)
	}
	window := bounds(a.homeView)
	resize := func(delta int32) {
		user.NewProc("SetWindowPos").Call(a.homeView, 0, 0, 0, uintptr(window.Right-window.Left), uintptr(window.Bottom-window.Top+delta), 0x16)
	}
	resize(-1)
	closed("resize")
	resize(0)
	open()
	send.Call(a.controls[imageAdvanced].handle, 0xf5, 0, 0)
	closed("collapse")
	send.Call(a.controls[imageAdvanced].handle, 0xf5, 0, 0)
	open()
	send.Call(a.controls[navLibrary].handle, 0xf5, 0, 0)
	closed("navigation")
	send.Call(a.controls[navHome].handle, 0xf5, 0, 0)
}

func testAdvancedPaint(t *testing.T, d *advancedPanel) {
	h := d.handles[infoBase]
	var area rect
	user.NewProc("GetClientRect").Call(h, pointer(&area))
	windowDC, _, _ := user.NewProc("GetDC").Call(h)
	defer user.NewProc("ReleaseDC").Call(h, windowDC)
	dc, _, _ := gdi.NewProc("CreateCompatibleDC").Call(windowDC)
	defer gdi.NewProc("DeleteDC").Call(dc)
	bitmap, _, _ := gdi.NewProc("CreateCompatibleBitmap").Call(windowDC, uintptr(area.Right), uintptr(area.Bottom))
	defer gdi.NewProc("DeleteObject").Call(bitmap)
	old, _, _ := gdi.NewProc("SelectObject").Call(dc, bitmap)
	defer gdi.NewProc("SelectObject").Call(dc, old)
	want := []uintptr{secondaryColor, greenColor, amberColor, errorColor}
	previous := d.status[0]
	defer func() { d.status[0] = previous }()
	for state, color := range want {
		d.status[0].state = parameterState(state)
		id := d.base + infoBase
		item := drawItem{controlID: uint32(id), hwnd: h, dc: dc, area: area, state: 0x10}
		if handled, _, _ := send.Call(d.app.homeView, 0x2b, uintptr(id), pointer(&item)); handled != 1 {
			t.Fatal("WM_DRAWITEM not handled")
		}
		get := func(x, y int32) uintptr {
			pixel, _, _ := gdi.NewProc("GetPixel").Call(dc, uintptr(x), uintptr(y))
			return pixel
		}
		x, y := area.Right/2, area.Bottom/2
		ring := func(radius int, want uintptr) bool {
			top := y - int32(d.app.px(radius))
			return get(x, top) == want || get(x, top+1) == want
		}
		if get(0, 0) != cardColor || get(x, y) != color || !ring(7, color) ||
			get(x-int32(d.app.px(7)), y-int32(d.app.px(7))) == color ||
			!ring(10, rgb(244, 244, 245)) {
			t.Fatalf("DPI %d, state %d: corner=%x stem=%x circle=%v diagonal=%x focus=%v", d.app.dpi, state,
				get(0, 0), get(x, y), ring(7, color), get(x-int32(d.app.px(7)), y-int32(d.app.px(7))), ring(10, rgb(244, 244, 245)))
		}
	}
}

func TestAdvancedStatusTransitions(t *testing.T) {
	for _, image := range []bool{false, true} {
		fields := textParams
		if image {
			fields = imageParams
		}
		v := presetValues(image, "")
		for _, f := range fields {
			e := advancedObserved{}
			var fail fieldObservation
			check := func(expected parameterState, supported, reset bool, draft, saved settings) {
				t.Helper()
				s := assessParameter(f, image, supported, reset, draft, saved, draft.problems(image), e, fail)
				if s.state != expected {
					t.Fatalf("%s: want %s, got %+v", f.key, parameterCaptions[expected], s)
				}
			}
			check(unknownParameter, false, false, v, v)
			check(unknownParameter, true, true, v, nil)
			check(pendingParameter, true, false, v, v) // Saved, no observation.
			bad := maps.Clone(v)
			bad[f.key] = "\n"
			check(failedParameter, true, false, bad, v)
			fact := fieldObservation{Actual: v[f.key], Target: v[f.key], Known: true}
			e = advancedObserved{fields: map[string]fieldObservation{f.key: fact}, ready: !image, launch: v}
			check(activeParameter, true, false, v, v)
			check(pendingParameter, true, true, v, v)
			fact.Failure = "运行失败"
			e.fields[f.key] = fact
			check(failedParameter, true, false, v, v)
			fact.Failure, fact.Overridden = "", true
			e.fields[f.key] = fact
			check(unknownParameter, true, false, v, v)
		}
	}
	text := presetValues(false, "")
	e := advancedObserved{ready: true, fields: map[string]fieldObservation{
		"context": {Actual: "131072", Known: true},
		"kv":      {Actual: "fp16", Known: true},
	}}
	if ctx := assessParameter(textParams[0], false, true, false, text, text, nil, e, fieldObservation{}); ctx.state != activeParameter {
		t.Fatal("unchanged effective context must stay green", ctx)
	}
	if kv := assessParameter(textParams[1], false, true, false, text, text, nil, e, fieldObservation{}); kv.state != pendingParameter {
		t.Fatal("only changed effective values should wait for reload", kv)
	}

	v := presetValues(true, "")
	v["width"], v["height"], v["steps"] = "2056", "2047", "0"
	problems := v.problems(true)
	if problems["steps"] == "" || problems["width"] == "" || problems["height"] == "" || problems["cfg"] != "" {
		t.Fatal(problems)
	}
}

func TestAdvancedImageObservation(t *testing.T) {
	cfg := portableConfig()
	cfg.advanced = presetValues(true, "")
	job, err := validateImageRequest(cfg, imageRequest{Prompt: "offline", Width: 768})
	if err != nil {
		t.Fatal(err)
	}
	tpl, err := cfg.template(waiID)
	if err != nil {
		t.Fatal(err)
	}
	graph := applyImageFields(tpl, job)
	facts := imageGraphEvidence(job, graph, nil)
	if f := facts["width"]; !f.Known || !f.Overridden || f.Actual != "768" || f.Target != "832" {
		t.Fatal(f)
	}
	if f := facts["seed"]; !f.Known || f.Overridden || f.Actual != strconv.FormatInt(job.Seed, 10) || f.Target != "-1" {
		t.Fatal(f)
	}
	dir := t.TempDir()
	now := time.Now()
	recordEvidence(dir, "generation", "", now, facts)
	recordEvidence(dir, "generation", "", now.Add(time.Second), imageGraphEvidence(job, graph, errors.New("fixture")))
	recordEvidence(dir, "generation", "", now, facts) // Late result must not win.
	got := readEvidence(dir, "generation").Fields
	if got["steps"].Failure == "" || !got["steps"].Known || got["steps"].Actual != "28" || got["width"].Failure != "" {
		t.Fatal(got)
	}
}

func TestAdvancedTextObservation(t *testing.T) {
	dir := t.TempDir()
	b := backend{script: filepath.Join(dir, "launcher.py")}
	engine := installation{Root: dir, Engine: "strata", Version: "0.1.77"}
	binding := model{Source: filepath.Join(dir, "source.json"), Engine: engine.Engine, Version: engine.Version, Name: "custom-ready"}
	runID := strings.Repeat("a", 32)
	run := filepath.Join(b.stateDir(), runID)
	if err := os.MkdirAll(run, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeJSON := func(path string, data any) {
		t.Helper()
		raw, err := json.Marshal(data)
		if err != nil {
			t.Fatal(err)
		}
		write(path, string(raw))
	}
	exe := "strata.exe"
	for _, name := range []string{exe, "strata-q4-lite.exe", "cublas64_13.dll", "cublasLt64_13.dll"} {
		write(filepath.Join(dir, name), "")
	}
	write(filepath.Join(dir, "engine-component.json"), `{"id":"strata-q4-lite","platform":"windows-x86_64","backend":"cuda","variant":"cuda13","version":"0.1.77"}`)
	writeJSON(filepath.Join(run, "config.json"), map[string]string{"exe": filepath.Join(dir, exe)})
	writeJSON(filepath.Join(b.stateDir(), "active.json"), map[string]string{"run": runID})
	writeJSON(filepath.Join(b.stateDir(), "last-ready.json"), readyLaunch{model: binding, Schema: 1, Run: runID, Executable: exe, Advanced: presetValues(false, "")})
	key := strings.Repeat("b", 43)
	write(filepath.Join(b.stateDir(), "api.key"), key)
	write(filepath.Join(b.stateDir(), "control.lock"), "")
	probe := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/metrics" || r.Header.Get("Authorization") != "Bearer "+key {
			w.WriteHeader(401)
			return
		}
		_, _ = w.Write([]byte(`{"native_effective":{"context":"131072","device":"CPU","reserve":"1536","vision":"开"}}`))
	}))
	defer probe.Close()
	port, _ := strconv.Atoi(strings.Split(probe.URL, ":")[2])
	writeJSON(filepath.Join(run, "status.json"), map[string]any{"phase": "ready", "model": binding.Name, "vision": true, "port": port})
	lock, err := tryStateLock(filepath.Join(run, "live.lock"), true)
	if err != nil || lock == nil {
		t.Fatal("fixture lock", err)
	}
	defer lock.Close()
	e := observeAdvanced(b, binding, engine, false)
	v := presetValues(false, "")
	v["thinking"] = "开"
	if err := (profile{Custom: map[string]settings{}, Applied: v}).save(b.stateDir(), binding); err != nil {
		t.Fatal(err)
	}
	g := nativeGateway{backend: b}
	body := g.thinkingDefault(httptest.NewRequest("POST", "/", nil), []byte(`{"model":"alias"}`))
	if !strings.Contains(string(body), `"enable_thinking":true`) {
		t.Fatalf("ready profile not applied: %s", body)
	}
	if !e.ready || e.fields["context"].Actual != "131072" || e.fields["reserve"].Failure == "" || e.fields["device"].Failure != "" || e.fields["tokens"].Known {
		t.Fatalf("bad evidence: %+v", e)
	}
	write(filepath.Join(run, "stop"), "")
	if got := observeAdvanced(b, binding, engine, false); got.ready || len(got.fields) != 0 {
		t.Fatalf("stopped run confirmed: %+v", got)
	}
}
