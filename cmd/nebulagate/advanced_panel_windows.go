package main

import (
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

const (
	presetList = 10 + iota
	presetName
	savePreset
	renamePreset
	deletePreset
	resetDraft
	applyDraft
	reloadDraft
	refreshAdvanced
	advancedNote
	presetNameLabel
)
const (
	fieldBase           = 100
	infoBase            = 200
	labelBase           = 300
	textPanelID         = 1000
	imagePanelID        = 1500
	advancedObservation = 0x8000 + 79
)

type advancedPanel struct {
	operation               *modelOperation
	app                     *application
	base, height            int
	expanded, bound         bool
	image, supported, reset bool
	binding                 model
	engine                  installation
	eligible                bool
	fields                  []parameter
	names                   []string
	profile                 profile
	handles                 map[int]uintptr
	observed                advancedObserved
	observation             chan advancedObserved
	status                  []parameterStatus
	failures                map[string]fieldObservation
	profileProblem          string
	updating, applying      bool
	invalidChoices          settings
}

func (d *advancedPanel) build() {
	a := d.app
	d.base, d.fields = textPanelID, textParams
	if d.image {
		d.base, d.fields = imagePanelID, imageParams
	}
	d.handles = map[int]uintptr{}
	add := func(id int, class, caption string, style uintptr, x, y, w, h int) {
		if class != "STATIC" {
			style |= 0x10000 // WS_TABSTOP
		}
		a.add(homePage, d.base+id, class, caption, style, 190+x, y, w, h, a.font)
		d.handles[id] = a.controls[d.base+id].handle
	}
	button := func(id int, caption string, x, y, w int) {
		add(id, "BUTTON", caption, 0x0b, x, y, w, 28)
	}
	add(advancedNote, "STATIC", "", 0, 0, 5, 533, 38)
	add(presetList, "COMBOBOX", "", 0x200003, 0, 46, 134, 245)
	add(presetNameLabel, "STATIC", "名称", 0, 144, 49, 35, 22)
	add(presetName, "EDIT", "", 0x800080, 181, 46, 132, 25)
	button(savePreset, "另存", 323, 44, 64)
	button(renamePreset, "改名", 396, 44, 64)
	button(deletePreset, "删除", 469, 44, 64)
	for i, f := range d.fields {
		x, y := i%2*270, 82+i/2*28
		add(labelBase+i, "STATIC", f.label, 0, x, y+3, 105, 23)
		add(infoBase+i, "BUTTON", f.label+"说明", 0x0b, x+106, y, 23, 24)
		if f.choices == "" {
			add(fieldBase+i, "EDIT", "", 0x800080, x+135, y, 128, 25)
		} else {
			add(fieldBase+i, "COMBOBOX", "", 0x200003, x+135, y, 128, 180)
			for _, s := range strings.Split(f.choices, "|") {
				send.Call(d.handles[fieldBase+i], 0x143, 0, str(s))
			}
		}
	}
	y := 82 + (len(d.fields)+1)/2*28 + 3
	button(refreshAdvanced, "刷新状态", 429, y, 104)
	button(resetDraft, "重置", 0, y, 86)
	button(applyDraft, "应用", 190, y, 86)
	button(reloadDraft, "应用并重载", 287, y, 131)
	d.height = y + 34
	d.updateEnabled()
}

func (d *advancedPanel) syncBinding() {
	if d.applying {
		return
	}
	a := d.app
	binding, engine, eligible := waiBinding, installation{}, a.choices.WAI && a.choices.Portable && a.choices.Checkpoint == ""
	if !d.image {
		var ok bool
		binding, ok = a.homeModel()
		// Existing profiles remain editable when the runtime or weights are offline.
		if !ok {
			for _, m := range a.library.Models {
				if m.Source == a.choices.Source && m.Engine == a.choices.Engine && m.Engine != "gguf" {
					m.Version = a.choices.Version
					binding = m
					_, ok = resolveEngine(a.engines, m)
					break
				}
			}
		}
		engine, _ = resolveEngine(a.engines, binding)
		eligible = ok && supportedText(binding)
	}
	if d.bound && d.binding == binding && d.engine.Root == engine.Root && d.eligible == eligible {
		return
	}
	d.bound, d.binding, d.engine, d.eligible = true, binding, engine, eligible
	d.profile, d.profileProblem = profile{}, ""
	d.observed, d.observation, d.failures = advancedObserved{}, nil, nil
	d.supported = eligible
	if eligible {
		p, err := loadProfile(a.backend.stateDir(), binding)
		d.profile = p
		if err != nil {
			d.profileProblem = err.Error()
			d.supported = p.Custom != nil
		}
	}
	note := "重载生效 · 思考随请求，客户端优先 · Control 可上调显存预留"
	if d.image {
		note = "新任务生效 · 请求宽高和种子优先 · 便携引擎每次出图重新加载"
	}
	if !eligible {
		note = "需 Strata 配置，GPU 编号非负，含 --mtp、--ple-gguf 且无外部草稿模型；当前沿用源配置"
		if d.image {
			note = "不支持：请选择 WAI v17 和 ComfyUI 便携；外部工作流自行管理参数"
		}
	}
	setText.Call(d.handles[advancedNote], str(note))
	d.fillNames("当前设置")
	d.selectPreset()
	d.updateEnabled()
	if d.supported && d.reset && !d.image {
		d.hint("尚未覆盖：加载沿用源配置。下列为编辑起点，修改后应用整组参数。点击 i 查看说明。")
	}
	if d.profileProblem != "" {
		d.hint("高级参数文件异常：" + d.profileProblem + "。值无效时可修正或重置再应用。")
	}
	d.refreshObservation()
}

func (d *advancedPanel) fillNames(name string) {
	d.names = append([]string{"当前设置"}, builtins...)
	d.names = append(d.names, slices.Sorted(maps.Keys(d.profile.Custom))...)
	h := d.handles[presetList]
	send.Call(h, 0x14b, 0, 0)
	for _, s := range d.names {
		send.Call(h, 0x143, 0, str(s))
	}
	send.Call(h, 0x14e, uintptr(slices.Index(d.names, name)), 0)
}

func (d *advancedPanel) selected() string {
	i := listIndex(d.handles[presetList], 0x147)
	if i < 0 || i >= len(d.names) {
		return ""
	}
	return d.names[i]
}
func (d *advancedPanel) selectPreset() {
	name := d.selected()
	v := d.profile.Custom[name]
	custom := name
	if v == nil {
		v = presetValues(d.image, name)
		custom = ""
	}
	if name == "当前设置" && d.profile.Applied != nil {
		v = d.profile.Applied
	}
	setText.Call(d.handles[presetName], str(custom))
	d.reset = name == "当前设置" && d.profile.Applied == nil
	d.showValues(v)
}
func (d *advancedPanel) showValues(v settings) {
	d.updating = true
	d.invalidChoices = settings{}
	for i, f := range d.fields {
		h := d.handles[fieldBase+i]
		if f.choices == "" {
			setText.Call(h, str(strings.ReplaceAll(v[f.key], "\x00", `\0`)))
		} else {
			index := slices.Index(strings.Split(f.choices, "|"), v[f.key])
			if index < 0 {
				d.invalidChoices[f.key] = v[f.key]
			}
			send.Call(h, 0x14e, uintptr(index), 0)
		}
	}
	d.updating = false
	d.updateEnabled()
	d.updateStatus()
}
func controlValue(h uintptr) string {
	n, _, _ := user.NewProc("GetWindowTextLengthW").Call(h)
	buf := make([]uint16, n+1)
	user.NewProc("GetWindowTextW").Call(h, pointer(&buf[0]), n+1)
	return syscall.UTF16ToString(buf)
}
func (d *advancedPanel) values() settings {
	v := settings{}
	for i, f := range d.fields {
		v[f.key] = strings.TrimSpace(controlValue(d.handles[fieldBase+i]))
		if f.choices != "" && v[f.key] == "" {
			v[f.key] = d.invalidChoices[f.key]
		}
	}
	return v
}
func (d *advancedPanel) updateEnabled() {
	if d.handles == nil {
		return
	}
	available := d.supported && !d.app.busy && !d.app.forcing && !d.app.closing && !d.applying
	for _, id := range []int{presetList, presetName, savePreset, renamePreset, deletePreset, resetDraft, applyDraft, reloadDraft} {
		enable.Call(d.handles[id], boolWord(available))
	}
	var v settings
	if available {
		v = d.values()
	}
	for i, f := range d.fields {
		on := available
		switch f.key {
		case "depth":
			on = on && v["method"] == "MTP"
		case "tokens", "device":
			on = on && v["vision"] == "开"
		case "threshold":
			on = on && v["wd"] == "开"
		}
		enable.Call(d.handles[fieldBase+i], boolWord(on))
	}
}
func boolWord(v bool) uintptr {
	if v {
		return 1
	}
	return 0
}
func (d *advancedPanel) hint(s string) {
	d.app.dismissAdvancedHelp()
	d.app.text(footer, strings.SplitN(s, "\n", 2)[0])
}

func (d *advancedPanel) refreshObservation() {
	if !d.expanded || d.app.page != homePage || d.app.closing || !d.supported || d.observation != nil || d.app.backend.script == "" {
		return
	}
	ch := make(chan advancedObserved, 1)
	d.observation = ch
	b, binding, engine, image, hwnd := d.app.backend, d.binding, d.engine, d.image, d.app.homeView
	go func() {
		ch <- observeAdvanced(b, binding, engine, image)
		post.Call(hwnd, advancedObservation, 0, 0)
	}()
}

func (d *advancedPanel) receiveObservation() {
	select {
	case d.observed = <-d.observation:
		d.observation = nil
		d.updateStatus()
	default:
	}
}

func (d *advancedPanel) updateStatus() {
	v := d.values()
	problems := v.problems(d.image)
	if d.status == nil {
		d.status = make([]parameterStatus, len(d.fields))
	}
	helpChanged := false
	for i, f := range d.fields {
		s := assessParameter(f, d.image, d.supported, d.reset, v, d.profile.Applied, problems, d.observed, d.failures[f.key])
		if !d.supported && d.profileProblem != "" {
			s.state, s.reason = failedParameter, d.profileProblem+"；请恢复可读的参数文件后重启启动器"
		}
		if d.status[i].state != s.state || d.status[i].reason == "" {
			h := d.handles[infoBase+i]
			setText.Call(h, str(f.label+"说明 · "+parameterCaptions[s.state]))
			user.NewProc("InvalidateRect").Call(h, 0, 0)
		}
		if d.app.helpPanel == d && d.app.helpIndex == i {
			helpChanged = d.status[i] != s
		}
		d.status[i] = s
	}
	if helpChanged {
		d.app.showAdvancedHelp()
	}
}

func (d *advancedPanel) paint(item *drawItem) bool {
	i := int(item.controlID) - d.base - infoBase
	if i < 0 || i >= len(d.fields) {
		return false
	}
	state := unknownParameter
	if d.status != nil {
		state = d.status[i].state
	}
	tints := [...]uintptr{secondaryColor, greenColor, amberColor, errorColor}
	dc, a := item.dc, d.app
	user.NewProc("FillRect").Call(dc, pointer(&item.area), a.card)
	tint := tints[state]
	disabled := item.state&drawDisabled != 0
	if disabled {
		roundBox(dc, item.area, a.px(12), cardColor, cardEdge)
		tint = disabledText
	}
	x, y := (item.area.Left+item.area.Right)/2, (item.area.Top+item.area.Bottom)/2
	stock, _, _ := gdi.NewProc("GetStockObject").Call(5) // NULL_BRUSH
	selectObject := gdi.NewProc("SelectObject")
	oldBrush, _, _ := selectObject.Call(dc, stock)
	defer selectObject.Call(dc, oldBrush)
	circle := func(radius int, color uintptr) {
		r := int32(a.px(radius))
		pen, _, _ := gdi.NewProc("CreatePen").Call(0, 1, color)
		old, _, _ := selectObject.Call(dc, pen)
		gdi.NewProc("Ellipse").Call(dc, uintptr(x-r), uintptr(y-r), uintptr(x+r+1), uintptr(y+r+1))
		selectObject.Call(dc, old)
		gdi.NewProc("DeleteObject").Call(pen)
	}
	if !disabled && item.state&0x10 != 0 && item.state&0x200 == 0 { // ODS_FOCUS, unless ODS_NOFOCUSRECT
		circle(10, rgb(244, 244, 245))
	}
	circle(7, tint)
	ink := brush(tint)
	for _, part := range []rect{
		{x, y - int32(a.px(4)), x + int32(a.px(1)), y - int32(a.px(2))},
		{x, y, x + int32(a.px(1)), y + int32(a.px(4))},
	} {
		user.NewProc("FillRect").Call(dc, pointer(&part), ink)
	}
	gdi.NewProc("DeleteObject").Call(ink)
	return true
}

func (d *advancedPanel) command(id, notify int) {
	if !d.expanded || d.app.page != homePage {
		return
	}
	if id >= infoBase && id < infoBase+len(d.fields) && notify == 0 {
		d.app.toggleAdvancedHelp(d, id-infoBase)
		return
	}
	if id == refreshAdvanced && notify == 0 {
		d.refreshObservation()
		return
	}
	if !d.supported || d.updating || d.applying || d.app.busy || d.app.forcing || d.app.closing {
		return
	}
	if id >= fieldBase && id < fieldBase+len(d.fields) {
		if notify == 1 || notify == 0x300 {
			d.reset = false
			delete(d.failures, d.fields[id-fieldBase].key)
			if notify == 1 {
				d.updateEnabled()
			}
			d.updateStatus()
		}
		return
	}
	if id == presetList && notify == 1 {
		d.selectPreset()
		d.hint("已载入草稿，应用后才生效。")
		return
	}
	if notify != 0 {
		return
	}
	switch id {
	case resetDraft:
		d.reset = true
		d.showValues(presetValues(d.image, ""))
		d.hint("应用后取消覆盖，恢复原配置；保留自定义预设。")
	case savePreset, renamePreset, deletePreset:
		old, name := d.selected(), strings.TrimSpace(controlValue(d.handles[presetName]))
		v := d.profile.Custom[old]
		if id == savePreset {
			old, v = "", d.values()
			if err := v.validate(d.image); err != nil {
				d.hint(err.Error())
				return
			}
		}
		if id == deletePreset {
			name = ""
		} else if name == "" {
			d.hint("请填写预设名称。")
			return
		}
		p, e := d.profile.edit(old, name, v)
		if e == nil {
			e = p.save(d.app.backend.stateDir(), d.binding)
		}
		if e != nil {
			d.hint(e.Error())
			return
		}
		d.profile = p
		if name == "" {
			name = "当前设置"
		}
		d.fillNames(name)
		d.selectPreset()
		d.hint("预设已更新，未应用。")
	case applyDraft, reloadDraft:
		v := d.values()
		if err := v.validate(d.image); err != nil {
			d.hint(err.Error())
			return
		}
		if d.reset {
			v = nil
		}
		d.startApply(v, id == reloadDraft)
	}
}

func (d *advancedPanel) startApply(v settings, reload bool) {
	a := d.app
	request := &advancedPanel{app: a, image: d.image, binding: d.binding, engine: d.engine, profile: d.profile}
	request.profile.Applied = v
	draft := d.values()
	attempted := settings{}
	for _, f := range d.fields {
		if d.profile.Applied != nil && v == nil {
			attempted[f.key] = draft[f.key]
		} else if v != nil {
			saved := f.initial
			if d.profile.Applied != nil {
				saved = d.profile.Applied[f.key]
			}
			if !sameParameter(f.key, saved, v[f.key]) {
				attempted[f.key] = draft[f.key]
			}
		}
	}
	for i, f := range d.fields {
		if d.status[i].state == pendingParameter && (reload || strings.HasPrefix(d.status[i].reason, "草稿")) {
			attempted[f.key] = draft[f.key]
		}
	}
	d.applying = true
	a.focusHome(d.handles[refreshAdvanced])
	d.hint("正在检查高级参数…")
	if reload && !d.image {
		request.operation = a.beginModel(true)
	}
	a.work("正在检查高级参数…", func() (string, error) {
		detail, err := request.apply(reload)
		saved, readErr := loadProfile(a.backend.stateDir(), request.binding)
		hint := detail
		if err != nil {
			hint = err.Error()
		}
		a.queue(func() {
			d.applying = false
			hint, err := hint, err
			if request.operation != nil && request.operation.canceled.Load() {
				hint, err = "已取消重载", nil
			}
			if readErr == nil {
				d.profile, d.profileProblem = saved, ""
			}
			d.failures = nil
			if err != nil {
				d.failures = map[string]fieldObservation{}
				for key, target := range attempted {
					d.failures[key] = fieldObservation{Target: target, Failure: hint + "；请排除原因后重试"}
				}
			}
			if reload && !d.image {
				if err == nil && request.operation != nil && !request.operation.canceled.Load() && !a.forcing {
					a.model = serviceStatus{Phase: "ready", Model: request.binding.Name, Run: request.operation.next}
					a.wake.resumeAuto()
				}
				d.observed, d.observation = advancedObserved{}, nil
			}
			d.hint(hint)
			d.updateStatus()
			d.refreshObservation()
		})
		return hint, nil // The footer already presents the operation error.
	})
}

func (d *advancedPanel) apply(reload bool) (string, error) {
	a := d.app
	b := a.backend
	b.operation = d.operation
	v := d.profile.Applied
	if v != nil {
		if err := v.validate(d.image); err != nil {
			return "", err
		}
	}
	if reload {
		if !slots.owner.TryLock() {
			return "", errAdvancedBusy
		}
		defer slots.owner.Unlock()
		if slots.waiting.Load() != 0 || !slots.requests.TryLock() {
			return "", errAdvancedBusy
		}
		defer slots.requests.Unlock()
		if !advancedIdle(a.imageWorker) {
			return "", errAdvancedBusy
		}
	}
	if d.image {
		cfg, err := loadImageConfig(b.stateDir())
		if err != nil || !cfg.portable {
			return "", errors.New("便携图片绑定已变更")
		}
		if _, err = cfg.template(waiID); err != nil {
			return "", err
		}
		if err = d.profile.save(b.stateDir(), d.binding); err != nil {
			return "", err
		}
		if reload {
			if _, err = loadImageConfig(b.stateDir()); err != nil {
				return "", err
			}
			return "已重载图片配置 · ComfyUI 将在新任务启动", nil
		}
		return "已应用 · 新图片任务生效", nil
	}
	if identifyStrata(d.engine.Root) != d.binding.Version || !supportedText(d.binding) {
		return "", errors.New("文字绑定已变更")
	}
	if _, err := b.modelActionWith("check", d.binding, d.engine, v); err != nil {
		return "", err
	}
	if !reload {
		return "已应用 · 思考随请求，其余下次加载生效", d.profile.save(b.stateDir(), d.binding)
	}
	s := a.imageWorker
	snap := s.snapshotActive()
	if snap.invalid || snap.live && (!snap.resolved || profilePath("", snap.record.model) != profilePath("", d.binding) || !strings.EqualFold(filepath.Clean(snap.engine.Root), filepath.Clean(d.engine.Root))) {
		return "", errors.New("运行中的模型与所选绑定不一致，请先手动卸载")
	}
	if v == nil || v["vision"] == "开" {
		if ok, e := b.cacheAutoSetting(); e != nil || !ok {
			return "", errors.New("视觉重载需要开启加载前清理")
		}
	}
	if !advancedIdle(s) {
		return "", errAdvancedBusy
	}
	if err := d.profile.save(b.stateDir(), d.binding); err != nil {
		return "", err
	}
	if snap.live {
		if d.operation != nil && (d.operation.canceled.Load() || filepath.Base(snap.run) != d.operation.previous) {
			return "", errors.New("运行已变更，已取消重载")
		}
		if stopped, err := s.stopModel(snap); err != nil || !stopped {
			return "", fmt.Errorf("设置已保存，未确认卸载：%v", err)
		}
	}
	slots.epoch.Add(1)
	if !advancedIdle(s) {
		return "", errors.New("已保存，当前繁忙；请稍后手动加载")
	}
	if _, err := b.modelActionWith("start", d.binding, d.engine, v); err != nil {
		return "", fmt.Errorf("已保存，重载失败：%w", err)
	}
	a.queue(a.refreshLastReady)
	return "已重载并通过就绪检查", nil
}

var errAdvancedBusy = errors.New("有任务、游戏或恢复操作，暂不能重载")

// Called under both slot leases; never queue a disruptive operation behind a stream.
func advancedIdle(s *imageSupervisor) bool {
	if s == nil || s.pending != nil || s.ctx.Err() != nil || s.gameBusy() || slots.waiting.Load() != 0 {
		return false
	}
	jobs, err := listImageJobs(s.stateDir())
	if err != nil {
		return false
	}
	for _, j := range jobs {
		if j.Phase == "running" || j.Phase == "queued" {
			return false
		}
	}
	return true
}
