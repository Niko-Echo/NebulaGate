package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

type readyLaunch struct {
	model
	Schema     int
	Run        string
	Executable string
	Advanced   settings
}

func (b backend) lastReady() (readyLaunch, error) {
	var record readyLaunch
	file, err := os.Open(filepath.Join(b.stateDir(), "last-ready.json"))
	if err != nil {
		return record, err
	}
	defer file.Close()
	err = json.NewDecoder(file).Decode(&record)
	executableOK := record.Engine == "strata" &&
		(record.Executable == "strata.exe" || record.Executable == "strata-q4-lite.exe") ||
		record.Engine == "basalt" && record.Executable == "basalt.exe"
	if err != nil || record.Schema != 1 || !executableOK || !validBinding(record.Engine, record.Version) ||
		!filepath.IsAbs(record.Source) || record.Name == "" {
		return readyLaunch{}, fmt.Errorf("上次就绪记录无法读取或版本不受支持")
	}
	return record, nil
}

func (a *application) refreshLastReady() {
	record, err := a.backend.lastReady()
	hint := "暂无可恢复的就绪记录 · 请在模型库选择配置和版本"
	switch {
	case err == nil:
		hint = fmt.Sprintf("上次就绪：%s %s · %s", engineLabel(record.Engine), record.Version, a.library.display(record.model))
	case !os.IsNotExist(err):
		hint = "上次就绪记录不可用 · 请在模型库重新加载"
	}
	a.text(lastReadyText, hint)
}

func (a *application) loadLastReady() {
	if modelLive(a.model.Phase) {
		return
	}
	record, err := a.backend.lastReady()
	if os.IsNotExist(err) {
		a.focusHome(a.controls[textChoice].handle)
		a.detail("请选择模型和引擎", false)
		return
	}
	if err != nil {
		a.detail(err.Error()+"。请在模型库重新加载。", true)
		return
	}
	if !regular(record.Source) {
		a.detail("上次的配置已移动或不可用。请重新导入并加载：\n"+record.Source, true)
		return
	}
	engine, found := resolveEngine(a.engines, record.model)
	if !found {
		a.detail(fmt.Sprintf("缺少上次使用的 %s %s · 请准备该版本并重新扫描",
			engineLabel(record.Engine), record.Version), false)
		return
	}
	a.runBoundModel("replay", record.model, engine)
}
