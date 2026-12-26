package main

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
)

const (
	navEngines = 600 + iota
	filterAll
	filterText
	filterImage
	addLocal
	nameEdit
	renameModel
	_
	gameSwitch
	ruleList
	addRule
	removeRule
	ruleStatus
	autoShare
	authStatus
	reauthorize
	gameHUD
	minimizeTray
	loginStart
	openLogs
)

type catalogRow struct {
	title, badge, status, detail string
	color                        uintptr
}

type roundTwo struct {
	filter                              int
	visibleModels, homeText, homeImages []int
	modelRows                           []catalogRow
	enginePicks                         map[string]string // family → version shown on its card
	transfer                            release
	failures                            map[release]string
	invalidSlots                        map[release]bool
	readyVersions                       map[string][]string
	startup                             func(bool) (bool, error)
	startupAvailable                    bool
}

var softwareCards = [...][2]int{{12, 160}, {166, 246}, {252, 408}, {414, 496}}

const engineCardTop, engineCardStride, engineCardHeight = 108, 92, 84
const engineInfoLeft, engineInfoRight, engineControlsLeft, engineControlsRight = 196, 520, 536, 716

func (a *application) buildRoundTwo() {
	p := libraryPage
	label := func(id int, s string, x, y, w, h int, font uintptr) {
		a.add(p, id, "STATIC", s, 0x4280, x, y, w, h, font)
	}
	button := func(id int, s string, x, y, w int) { a.add(p, id, "BUTTON", s, 0x1000b, x, y, w, 30, a.font) }
	combo := func(id, x, y, w int) { a.add(p, id, "COMBOBOX", "", 0x210003, x, y, w, 160, a.font) }
	list := func(id, y, w, h, row int) {
		// LBS_OWNERDRAWFIXED | HASSTRINGS | NOINTEGRALHEIGHT | NOTIFY
		a.add(p, id, "LISTBOX", "", 0x210151, 184, y, w, h, a.font)
		send.Call(a.controls[id].handle, 0x1a0, 0, uintptr(a.px(row)))
	}
	label(220, "模型库", 174, 14, 500, 36, a.hero)
	for i, name := range []string{"全部", "文字模型", "绘图模型"} {
		a.add(p, filterAll+i, "BUTTON", name, 0x1000b, 184+i*86, 73, 82, 28, a.font)
	}
	button(importModel, "导入配置", 489, 72, 100)
	button(addLocal, "添加本地模型", 597, 72, 131)
	list(modelList, 114, 426, 220, 44)
	button(checkModel, "检查文件", 620, 114, 108)
	button(startModel, "加载", 620, 154, 108)
	button(removeModel, "移除记录", 620, 194, 108)
	label(sourceText, "", 184, 342, 544, 24, a.small)
	label(221, "显示名称", 184, 374, 78, 30, a.font)
	a.add(p, nameEdit, "EDIT", "", 0x810080, 268, 374, 342, 30, a.font)
	send.Call(a.controls[nameEdit].handle, 0xc5, 96, 0)
	button(renameModel, "重命名", 620, 374, 108)
	label(222, "在首页选择引擎，自动检查组合兼容性", 184, 414, 418, 30, a.small)
	button(saveModel, "保存模型", 620, 414, 108)
	label(223, "清空名称可恢复原名。绘图模型在发起任务时加载，任务结束后释放。", 184, 454, 544, 24, a.small)

	p = enginePage
	label(230, "引擎库", 174, 14, 500, 36, a.hero)
	button(refreshOfficial, "刷新官方版本", 184, 70, 130)
	button(importRuntime, "导入本地引擎", 322, 70, 130)
	for i := range families {
		y := engineCardTop + i*engineCardStride
		width := engineInfoRight - engineInfoLeft
		a.add(p, engineNameID+i, "STATIC", "", 0x8280, engineInfoLeft, y+6, width, 22, a.font)
		a.add(p, engineStatusID+i, "STATIC", "", 0x8280, engineInfoLeft, y+30, width, 20, a.small)
		a.add(p, enginePathID+i, "STATIC", "", 0x4280, engineInfoLeft, y+52, width, 18, a.small)
		combo(engineComboID+i, engineControlsLeft, y+6, engineControlsRight-engineControlsLeft)
		button(engineActionID+i, "下载", engineControlsLeft, y+44, engineControlsRight-engineControlsLeft)
	}
	label(232, "兼容发布包须通过 SHA-256 校验 · 右键版本可回退模型绑定", 184, 389, 544, 24, a.small)

	p = settingsPage
	label(233, "Windows 内存清理", 184, 24, 544, 22, a.heading)
	button(cleanCache, "立即清理", 184, 52, 100)
	button(cacheToggle, "", 292, 52, 156)
	button(cacheAfterToggle, "", 456, 52, 156)
	button(cacheAdminButton, "请求授权", 620, 52, 108)
	label(234, "", 184, 87, 544, 20, a.small)
	a.add(p, cacheStatus, "STATIC", "尚未执行清理", 0x80, 184, 109, 544, 39, a.small)
	label(235, "游戏联动", 184, 177, 136, 22, a.heading)
	label(ruleStatus, "", 326, 177, 402, 22, a.small)
	button(gameSwitch, "", 184, 203, 102)
	combo(ruleList, 294, 203, 238)
	button(addRule, "添加 .exe", 540, 203, 98)
	button(removeRule, "移除", 646, 203, 82)
	label(237, "远程共享 · Tailscale", 184, 263, 210, 24, a.heading)
	label(authStatus, "", 396, 263, 332, 24, a.small)
	button(autoShare, "", 184, 290, 162)
	button(wakeSwitch, "自动唤醒：常关", 354, 290, 198)
	button(reauthorize, "重新授权", 560, 290, 168)
	combo(wakeIdle, 184, 328, 204)
	for _, minutes := range idleMinutes {
		s := "空闲卸载：永不"
		if minutes > 0 {
			s = fmt.Sprintf("空闲卸载：%d 分钟", minutes)
		}
		send.Call(a.controls[wakeIdle].handle, 0x143, 0, str(s))
	}
	button(wakeManualSwitch, "手动卸载暂停：开", 396, 328, 162)
	button(wakeGameSwitch, "游戏暂停：开", 566, 328, 162)
	label(236, "自定义策略 · 仅自定义档生效", 184, 366, 204, 30, a.small)
	button(wakeTimeoutSwitch, "超时 120s", 396, 366, 136)
	button(wakeCooldownSwitch, "冷却 10s", 540, 366, 136)
	button(wakeHelp, "ⓘ", 684, 366, 44)
	label(238, "HUD 与常规", 184, 425, 544, 24, a.heading)
	button(gameHUD, "", 184, 454, 152)
	button(minimizeTray, "", 344, 454, 148)
	button(loginStart, "", 500, 454, 104)
	button(openLogs, "打开日志目录", 612, 454, 116)
}

func (a *application) renderRows() {
	list := a.controls[modelList].handle
	send.Call(list, 0x184, 0, 0)
	a.visibleModels, a.modelRows = nil, nil
	for i, m := range a.library.Models {
		image := m.Engine == portableEngine
		if a.filter == 1 && image || a.filter == 2 && !image {
			continue
		}
		row := a.modelRow(m)
		a.visibleModels = append(a.visibleModels, i)
		a.modelRows = append(a.modelRows, row)
		send.Call(list, 0x180, 0, str(row.title+"  "+row.badge+"  "+row.detail+"  "+row.status))
	}
	idx := slices.Index(a.visibleModels, a.modelIndex)
	if idx < 0 && a.pending == nil && len(a.visibleModels) > 0 {
		idx = 0
		a.modelIndex = a.visibleModels[0]
	}
	send.Call(list, 0x186, uintptr(idx), 0)
	for id := filterAll; id <= filterImage; id++ {
		if h := a.controls[id].handle; h != 0 {
			user.NewProc("InvalidateRect").Call(h, 0, 0)
		}
	}
}

func (a *application) paintRow(d *drawItem) {
	rows := a.modelRows
	bg := controlColor
	if d.state&1 != 0 {
		bg = selectedColor
	}
	fillColor(d.dc, d.area, bg)
	if int(d.itemID) >= len(rows) {
		return
	}
	row := rows[d.itemID]
	area := d.area
	mid := (area.Bottom + area.Top) / 2
	left := area.Left + int32(a.px(10))
	right := area.Right - int32(a.px(8))
	if row.badge != "" {
		r := rect{left, mid - int32(a.px(11)), left + int32(a.px(42)), mid + int32(a.px(11))}
		roundBox(d.dc, r, a.px(10), slotColor, controlEdge)
		drawLineText(d.dc, a.small, r, row.badge, secondaryColor, 1)
		left = r.Right + int32(a.px(8))
	}
	split := right - int32(a.px(104))
	a.statusDot(d.dc, rect{split, area.Top, right, area.Bottom}, row.color, 0)
	drawLineText(d.dc, a.small, rect{split + int32(a.px(13)), area.Top, right, area.Bottom}, row.status, row.color, 0)
	drawLineText(d.dc, a.font, rect{left, area.Top, split - 5, mid}, row.title, textColor, 0)
	drawLineText(d.dc, a.small, rect{left, mid, split - 5, area.Bottom}, row.detail, secondaryColor, 0)
}

func (a *application) roundCommand(id int) bool {
	switch id {
	case filterAll, filterText, filterImage:
		defer a.batchPageRedraw()()
		a.filter, a.pending, a.modelIndex = id-filterAll, nil, -1
		a.renderRows()
		a.renderBinding()
	case renameModel:
		m, ok := a.binding()
		if !ok || a.pending != nil || a.libraryErr != nil {
			return true
		}
		name := strings.TrimSpace(controlValue(a.controls[nameEdit].handle))
		next := a.library.withName(m, name)
		if err := next.save(a.libraryPath); err != nil {
			a.detail(err.Error(), true)
			return true
		}
		a.library = next
		a.renderModels()
		a.detail("已更新显示名称 · "+next.display(m), false)
	case addLocal:
		path, err := pickFile(a.hwnd, "本地模型 · GGUF / 完整检查点 / Anima 扩散模型", "*.gguf;*.safetensors;*.json")
		if err != nil {
			a.detail(err.Error(), true)
		} else if path != "" {
			a.importPath(path)
		}
	default:
		return a.softwareCommand(id)
	}
	return true
}

func (a *application) modelRow(m model) catalogRow {
	row := catalogRow{title: a.library.display(m), badge: "文字", detail: engineLabel(m.Engine) + "  " + m.Version, status: "就绪", color: greenColor}
	if m.Engine == portableEngine {
		row.badge = "绘图"
		if !regular(m.Source) || !a.imageAssets.engine {
			row.status, row.color = "缺文件", errorColor
		}
		if layout := locateImageModel(m.Source); layout.anima {
			row.detail = "Anima · " + row.detail
			if _, _, err := layout.companions(); err != nil {
				row.detail, row.status, row.color = err.Error(), "缺文件", errorColor
			}
		}
	} else {
		row.detail = "配置文件"
		if path := primary(m.Source); strings.EqualFold(filepath.Ext(path), ".gguf") {
			meta, err := header(path)
			if err != nil {
				row.status, row.color = "检查文件", errorColor
			} else {
				row.detail = meta
			}
		}
		if m.Engine != "gguf" && checkTextFiles(m) != nil {
			row.status, row.color = "缺文件", errorColor
		}
	}
	return row
}

func (a *application) engineRow(r release) catalogRow {
	row := catalogRow{title: engineLabel(r.Engine), color: mutedColor, status: "未安装", detail: fmt.Sprintf("官方发布 %.1f MiB · SHA-256 校验", float64(r.Bytes)/(1<<20))}
	if a.library.Preferred[r.Engine] == r.Version {
		row.title += " · 首选"
	}
	switch {
	case r.Engine == portableEngine:
		row.detail = filepath.Dir(portableConfig().Root)
		row.status = "未检测到便携组件 · 仅支持本机复用"
		if a.imageAssets.engine {
			row.status, row.color = "已就绪 · 本机复用", greenColor
			switch {
			case a.choices.Portable && a.choices.WAI && a.imageAssets.weights:
				row.status = "已就绪 · 当前绘图引擎"
			case !a.choices.WAI || !a.imageAssets.weights:
				row.status = "已就绪 · 请先在首页选择可用绘图模型"
			}
		}
	case r == a.transfer:
		row.color, row.status = launcherAccent, fmt.Sprintf("下载中 · %d%%", a.downloadProgress)
		switch {
		case a.cancel == nil:
			row.status = "正在取消…"
		case a.downloadProgress >= 100:
			row.status = "正在校验并解包…"
		}
	default:
		if e, ok := resolveEngine(a.engines, model{Engine: r.Engine, Version: r.Version}); ok {
			row.detail, row.status, row.color = e.Root, "已就绪 · "+e.Origin, greenColor
			if !slices.Contains(a.readyVersions[r.Engine], r.Version) {
				row.status, row.color = "待准备运行环境", errorColor
			}
			if a.choices.Engine == r.Engine && a.choices.Version == r.Version {
				row.status += " · 当前选择"
			}
		} else if a.invalidSlots[r] {
			row.status, row.color = "校验失败 · 已阻止覆盖", errorColor
			row.detail = filepath.Join(a.home, "engines", r.Engine, r.Version)
		} else if failure := a.failures[r]; failure != "" {
			row.status, row.color = failure, errorColor
		}
	}
	return row
}
