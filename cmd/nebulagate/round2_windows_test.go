package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Reuse the non-input desktop and its production message dispatch.
func testRoundTwoControls(t *testing.T, a *application, dir string) {
	t.Helper()
	a.sampling = true
	defer a.hideOverlay()
	a.home, a.libraryPath = dir, filepath.Join(dir, "models.json")
	click := func(id int) { send.Call(a.controls[id].handle, 0xf5, 0, 0) }
	enabled := func(id int) bool {
		v, _, _ := user.NewProc("IsWindowEnabled").Call(a.controls[id].handle)
		return v != 0
	}
	click(navLibrary)
	if a.page != libraryPage {
		t.Fatal("library navigation")
	}
	original := a.library.Models[0]
	a.modelIndex = 0
	a.renderModels()
	a.text(nameEdit, "Miaomiao · 128K")
	click(renameModel)
	if comboText(a.controls[textChoice].handle, 1) != "Miaomiao · 128K" || a.library.Models[0] != original {
		t.Fatal("text rename changed identity or missed Home")
	}
	path := fixtureFile(t, dir, "draw/local.safetensors", "fixture")
	a.importPath(path)
	if a.pending == nil || !enabled(saveModel) {
		t.Fatal("portable binding unavailable")
	}
	click(saveModel)
	click(filterImage)
	if len(a.visibleModels) == 0 || len(a.homeImages) != len(a.visibleModels) {
		t.Fatal("image filter")
	}
	index := len(a.visibleModels) - 1
	send.Call(a.controls[modelList].handle, 0x186, uintptr(index), 0)
	a.command(modelList, 1)
	a.text(nameEdit, "Studio & Ink")
	click(renameModel)
	l, err := openLibrary(a.libraryPath)
	m, ok := a.binding()
	if err != nil || !ok || m.Source != path || m.Name != "local" || l.display(m) != "Studio & Ink" || comboText(a.controls[imageChoice].handle, uintptr(index+1)) != "Studio & Ink" {
		t.Fatal("filtered image rename", m, err)
	}
	send.Call(a.controls[imageChoice].handle, 0x14e, uintptr(index+1), 0)
	a.command(imageChoice, 1)
	if a.choices.Checkpoint != path || a.choices.Portable {
		t.Fatal("image choice changed binding")
	}
	a.forgetRecord()
	if !regular(path) || a.choices.WAI || a.choices.Checkpoint != "" || a.library.display(m) != "local" {
		t.Fatal("record-only removal")
	}
	click(filterText)
	if !slices.Equal(a.visibleModels, []int{0}) {
		t.Fatal(a.visibleModels)
	}
	click(filterAll)
	gguf := fixtureFile(t, dir, "weights/sample.gguf", "fixture")
	a.importPath(gguf)
	click(saveModel)
	a.importPath(gguf)
	if a.pending != nil {
		t.Fatal("duplicate local record")
	}
	text, _ := a.binding()
	if text.Engine != "gguf" || text.Version != "" || text.Source != gguf {
		t.Fatal(text)
	}
	click(navEngines)
	if a.page != enginePage {
		t.Fatal("engine navigation")
	}
	testEngineCards(t, a, dir)
	if a.library.Models[a.modelIndex].Version != "" || a.library.Preferred["basalt"] != "0.7.0" || a.library.Models[0] != original || !regular(gguf) {
		t.Fatal("rollback changed unrelated records")
	}
	click(navSettings)
	if a.page != settingsPage {
		t.Fatal("settings navigation")
	}
	for id, c := range a.controls {
		if c.page != settingsPage {
			continue
		}
		var b rect
		user.NewProc("GetWindowRect").Call(c.handle, pointer(&b))
		user.NewProc("MapWindowPoints").Call(0, a.hwnd, pointer(&b), 2)
		if !slices.ContainsFunc(softwareCards[:], func(card [2]int) bool {
			return b.Top >= int32(a.px(card[0]+11)) && b.Bottom <= int32(a.px(card[1]-11)) && b.Left >= int32(a.px(184)) && b.Right <= int32(a.px(728))
		}) {
			t.Fatalf("DPI %d: settings control %d outside padded card: %v", a.dpi, id, b)
		}
	}
	before := a.monitor.config()
	click(wakeSwitch)
	if a.wake.mode() != wakeAuto || !enabled(wakeIdle) {
		t.Fatal("custom controls unavailable")
	}
	send.Call(a.controls[wakeIdle].handle, 0x14e, 2, 0)
	a.command(wakeIdle, 1)
	click(wakeManualSwitch)
	if p, e := loadWakePolicy(a.backend.stateDir()); e != nil || p.Idle != 5 || p.Manual || !p.Game {
		t.Fatal(p, e)
	}
	click(wakeManualSwitch)
	a.wake.manualUnload()
	a.updateButtons()
	click(wakeSwitch)
	if a.wake.mode() != wakeAuto {
		t.Fatal("resume advanced the mode")
	}
	click(wakeSwitch)
	if a.wake.mode() != wakeOn || enabled(wakeIdle) {
		t.Fatal("always on")
	}
	click(wakeSwitch)
	if a.wake.mode() != wakeOff {
		t.Fatal("always off")
	}
	click(gameHUD)
	click(minimizeTray)
	click(gameSwitch)
	var saved monitorState
	saved.load(a.backend.stateDir())
	after := saved.config()
	if after.HideHUDInGame == before.HideHUDInGame || after.MinimizeTray == before.MinimizeTray || (after.Mode == gameOff) == (before.Mode == gameOff) {
		t.Fatal("software toggles did not persist")
	}
	if err := after.addGame(`C:\Games\Example.exe`); err != nil {
		t.Fatal(err)
	}
	if err := after.addGame("EXAMPLE.exe"); err == nil {
		t.Fatal("duplicate game rule")
	}
	if !a.saveMonitor(after) {
		t.Fatal("game save")
	}
	a.renderSoftware()
	send.Call(a.controls[ruleList].handle, 0x14e, uintptr(len(rules(after.Include))-1), 0)
	click(removeRule)
	if listed(a.monitor.config().Include, "example.exe") {
		t.Fatal("removed rule remains active")
	}
	click(navHome)
}

func testEngineCards(t *testing.T, a *application, dir string) {
	t.Helper()
	click := func(id int) { send.Call(a.controls[id].handle, 0xf5, 0, 0) }
	value := func(id int) string { return controlValue(a.controls[id].handle) }
	assertAction := func(i int, label string, enabled bool) {
		t.Helper()
		id := engineActionID + i
		on, _, _ := user.NewProc("IsWindowEnabled").Call(a.controls[id].handle)
		if value(id) != label || (on != 0) != enabled {
			t.Fatalf("card %d action %q enabled=%v, want %q enabled=%v", i, value(id), on != 0, label, enabled)
		}
	}
	selectVersion := func(i int, label string) {
		t.Helper()
		h := a.controls[engineComboID+i].handle
		count, _, _ := send.Call(h, 0x146, 0, 0) // CB_GETCOUNT
		for j := uintptr(0); j < count; j++ {
			if comboText(h, j) == label {
				send.Call(h, 0x14e, j, 0)
				send.Call(a.hwnd, 0x0111, uintptr(engineComboID+i)|1<<16, h)
				return
			}
		}
		t.Fatalf("card %d is missing %q", i, label)
	}
	controls := 0
	for id, c := range a.controls {
		if c.page != enginePage {
			continue
		}
		controls++
		var b rect
		user.NewProc("GetWindowRect").Call(c.handle, pointer(&b))
		user.NewProc("MapWindowPoints").Call(0, a.hwnd, pointer(&b), 2)
		if b.Left < int32(a.px(172)) || b.Right > int32(a.px(740)) || b.Top < 0 || b.Bottom > int32(a.px(505)) {
			t.Fatalf("DPI %d: engine control %d outside page: %v", a.dpi, id, b)
		}
	}
	if controls != 19 { // title, two commands, five controls per card, hint
		t.Fatalf("engine controls: %d", controls)
	}
	a.engines = []installation{
		{Engine: "strata", Version: "0.1.74", Root: filepath.Join(dir, "strata")},
		{Engine: "basalt", Version: "0.7.0", Root: filepath.Join(dir, "basalt-070")},
		{Engine: "basalt", Version: "0.7.1", Root: filepath.Join(dir, "basalt-071")},
	}
	a.backend.python = fixtureFile(t, dir, "fixture-python.exe", "")
	a.backend.basaltPython = a.backend.python
	a.choices.Engine, a.choices.Version = "basalt", "0.7.0"
	a.renderEngines()
	a.imageAssets = portableImageAssets{}
	a.syncPicks()
	a.renderEngineSelection()
	for i, version := range []string{"0.1.74", "0.7.0", portableVersion} {
		r, ok := a.engineCardView(i)
		if !ok || r.Version != version {
			t.Fatalf("card %d default = %+v, want %s", i, r, version)
		}
	}
	assertAction(0, "切换", true)
	assertAction(1, "当前使用", false)
	testEngineComboPaint(t, a, 1, "✓ 0.7.0 · 当前", rgb(16, 185, 129))
	assertAction(2, "本机未安装", false)
	if got := comboText(a.controls[engineComboID+2].handle, 0); strings.Contains(got, "可下载") || strings.HasPrefix(got, "↓ ") || strings.HasPrefix(got, "✓ ") {
		t.Fatalf("missing portable incorrectly marked: %q", got)
	}
	selectVersion(0, "↓ 0.1.77 · 可下载")
	assertAction(0, "下载", true)
	testEngineComboPaint(t, a, 0, "↓ 0.1.77 · 可下载", rgb(161, 161, 170))
	selectVersion(1, "✓ 0.7.1 · 已装")
	assertAction(1, "切换", true)
	testEngineComboPaint(t, a, 1, "✓ 0.7.1 · 已装", rgb(16, 185, 129))
	if got := comboText(a.controls[engineComboID+1].handle, 1); got != "✓ 0.7.0 · 当前" {
		t.Fatalf("browsing another version changed the current badge: %q", got)
	}
	a.renderEngines()
	if r, _ := a.engineCardView(0); r.Version != "0.1.77" {
		t.Fatalf("different card or refresh reset Strata dropdown: %+v", r)
	}
	click(engineActionID + 1)
	if a.page != homePage || a.choices.Engine != "basalt" || a.choices.Version != "0.7.1" {
		t.Fatal("Basalt action did not switch to the displayed version")
	}
	click(navEngines)
	testEngineComboPaint(t, a, 1, "✓ 0.7.1 · 当前", rgb(16, 185, 129))
	r, _ := a.engineCardView(1)
	if a.previous(r) != "0.7.0" {
		t.Fatal("missing rollback")
	}
	a.applyRollback(r, "0.7.0")

	r, _ = a.engineCardView(0)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a.busy, a.transfer, a.cancel, a.downloadProgress = true, r, cancel, 42
	a.renderEngineSelection()
	assertAction(0, "取消", true)
	assertAction(1, "当前使用", false)
	if !strings.Contains(value(engineStatusID), "42%") {
		t.Fatal("transfer progress did not reach Strata card")
	}
	click(engineActionID)
	if ctx.Err() != context.Canceled || !strings.Contains(value(engineStatusID), "正在取消") {
		t.Fatal("cancel click did not cancel the transfer or update status")
	}
	assertAction(0, "取消", false)
	a.busy, a.transfer = false, release{}
	a.choices.WAI, a.choices.Portable = false, false
	a.imageAssets = portableImageAssets{engine: true}
	a.syncPicks()
	a.renderEngineSelection()
	assertAction(2, "需选择绘图模型", false)
	if got := comboText(a.controls[engineComboID+2].handle, 0); !strings.HasPrefix(got, "✓ ") || !strings.HasSuffix(got, " · 已装") {
		t.Fatal("installed ComfyUI version is not marked")
	}
	a.choices.WAI = true
	a.imageAssets.weights = true
	a.renderEngineSelection()
	assertAction(2, "切换", true)
	click(engineActionID + 2)
	saved, err := readChoices(a.backend.stateDir())
	if err != nil || a.page != homePage || !saved.Portable || saved.Engine != "basalt" || saved.Version != "0.7.0" {
		t.Fatal("portable switch did not persist independently of the text engine")
	}
}

func testEngineComboPaint(t *testing.T, a *application, card int, want string, color uintptr) {
	t.Helper()
	h := a.controls[engineComboID+card].handle
	index := listIndex(h, comboGetSelection)
	if got := comboText(h, uintptr(index)); got != want {
		t.Fatalf("card %d label = %q, want %q", card, got, want)
	}
	dc, pixel, release := comboPaintSurface(t, h, a.px(220), a.px(180))
	defer release()
	var text rect
	font, _, _ := send.Call(h, 0x31, 0, 0)
	old, _, _ := selectObject.Call(dc, font)
	drawText.Call(dc, pointer(utf16(want)), ^uintptr(0), pointer(&text), 0x0c20) // CALCRECT | NOPREFIX | SINGLELINE
	selectObject.Call(dc, old)
	checkPaint := func(area rect, rightPadding int, caption string) {
		t.Helper()
		left, right := area.Left+int32(a.px(10)), area.Right-int32(a.px(rightPadding))
		if text.Right > right-left || text.Bottom > area.Bottom-area.Top {
			t.Fatalf("DPI %d: %s label %q (%v) does not fit %v", a.dpi, caption, want, text, area)
		}
		for y := area.Top + 2; y < area.Bottom-2; y++ {
			for x := left; x < right; x++ {
				if pixel(x, y) == color {
					return
				}
			}
		}
		t.Fatalf("DPI %d: %s label %q missing foreground %#x", a.dpi, caption, want, color)
	}
	var face rect
	user.NewProc("GetClientRect").Call(h, pointer(&face))
	send.Call(h, 0x0318, dc, 0) // WM_PRINTCLIENT
	checkPaint(face, 25, "closed")

	send.Call(h, 0x014f, 1, 0) // CB_SHOWDROPDOWN
	defer send.Call(h, 0x014f, 0, 0)
	list := comboInfo(h).list
	var row rect
	send.Call(list, 0x0198, uintptr(index), pointer(&row)) // LB_GETITEMRECT
	send.Call(list, 0x0318, dc, 0)
	if got := pixel(row.Right-5, (row.Top+row.Bottom)/2); got != selectedColor {
		t.Fatalf("DPI %d: highlighted row background = %#x, want %#x", a.dpi, got, selectedColor)
	}
	checkPaint(row, 7, "highlighted")
}

func TestRoundTwoImageSnapshot(t *testing.T) {
	dir := t.TempDir()
	file := fixtureFile(t, dir, "first.safetensors", "fixture")
	c := homeChoices{Schema: 1, Mode: autoMode}
	c.selectImage(file, true)
	if err := c.save(dir); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadImageConfig(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := validateImageRequest(cfg, imageRequest{Prompt: "test", Workflow: waiID}); err == nil {
		t.Fatal("explicit WAI identity silently rebound")
	}
	j, err := createImageJob(dir, imageRequest{Prompt: "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	c.selectImage(waiPath(), true)
	if err := c.save(dir); err != nil {
		t.Fatal(err)
	}
	got, err := readImageJob(dir, j.ID)
	if err != nil || got.Checkpoint != file {
		t.Fatal("queued checkpoint lost", err)
	}
	tpl, err := cfg.template(got.Workflow)
	if err != nil || tpl.Workflow["1"].Inputs["ckpt_name"] != "first.safetensors" {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(publicJob(got))
	if strings.Contains(string(raw), "safetensors") {
		t.Fatal("private path leaked")
	}
	a := application{choices: c}
	a.includeWAI()
	if len(a.library.Models) != 1 {
		t.Fatal("legacy WAI migration")
	}
	a.library = library{HideWAI: true}
	a.includeWAI()
	if len(a.library.Models) != 0 {
		t.Fatal("removed WAI returned")
	}
}

func TestRoundTwoPreflightAndPins(t *testing.T) {
	dir := t.TempDir()
	path := fixtureFile(t, dir, "text.json", `{"model_name":"real","exe":"component:strata-q4-lite","args":["--pack",".","--mtp=extra"]}`)
	m := model{Source: path, Engine: "strata"}
	if checkTextFiles(m) == nil {
		t.Fatal("missing secondary path ignored")
	}
	fixtureFile(t, dir, "extra", "x")
	if err := checkTextFiles(m); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil || checkTextFiles(m) == nil {
		t.Fatal("missing source ignored")
	}
	for _, r := range releases {
		if !trustedRelease(r) {
			t.Fatal("missing pin", r)
		}
		r.Bytes++
		if trustedRelease(r) {
			t.Fatal("untrusted manifest accepted")
		}
	}
}
