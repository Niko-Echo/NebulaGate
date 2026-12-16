package main

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

type parameterState int

const (
	unknownParameter parameterState = iota
	activeParameter
	pendingParameter
	failedParameter
)

var parameterCaptions = [...]string{"未知／不适用", "已确认生效", "待生效", "无效／失败"}

type fieldObservation struct {
	Actual, Target, Note, Failure string
	Known, Overridden             bool
}

type advancedEvidence struct {
	Run    string
	At     time.Time
	Fields map[string]fieldObservation
}

var evidenceMu sync.Mutex

func readEvidence(dir, channel string) (e advancedEvidence) {
	if readJSON(filepath.Join(dir, "advanced-observed-"+channel+".json"), &e) != nil {
		return advancedEvidence{}
	}
	return e
}

func recordEvidence(dir, channel, run string, at time.Time, fields map[string]fieldObservation) {
	evidenceMu.Lock()
	defer evidenceMu.Unlock()
	old := readEvidence(dir, channel)
	if old.At.After(at) {
		return
	}
	if old.Run == run {
		for k, f := range fields {
			if previous := old.Fields[k]; f.Failure != "" && !f.Known && previous.Known {
				f.Actual, f.Known = previous.Actual, true
				f.Note = "显示上次成功确认的值"
				fields[k] = f
			}
		}
	}
	if data, err := json.Marshal(advancedEvidence{run, at, fields}); err == nil {
		_ = atomicWrite(filepath.Join(dir, "advanced-observed-"+channel+".json"), data)
	}
}

type advancedObserved struct {
	fields map[string]fieldObservation
	launch settings
	ready  bool
}

var advancedProbe = http.Client{
	Timeout:       2 * time.Second,
	Transport:     &http.Transport{DisableKeepAlives: true},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func observeAdvanced(b backend, binding model, engine installation, image bool) advancedObserved {
	dir := b.stateDir()
	observed := advancedObserved{fields: map[string]fieldObservation{}}
	if image {
		for _, channel := range []string{"generation", "comfy", "wd", "review"} {
			maps.Copy(observed.fields, readEvidence(dir, channel).Fields)
		}
		return observed
	}
	run, err := b.activeRun()
	rec, recErr := b.lastReady()
	if err != nil || recErr != nil || run == "" || filepath.Base(run) != rec.Run ||
		profilePath("", rec.model) != profilePath("", binding) ||
		identifyStrata(engine.Root) != binding.Version {
		return observed
	}
	// Distinguish two component installs of the same release.
	var config struct{ Exe string }
	if readJSON(filepath.Join(run, "config.json"), &config) != nil ||
		!strings.EqualFold(filepath.Clean(filepath.Join(engine.Root, rec.Executable)), filepath.Clean(config.Exe)) {
		return observed
	}
	port, key, text, vision := b.gatewayChatTarget()
	if !text && !vision {
		return observed
	}
	observed.ready, observed.launch = true, rec.Advanced
	req, err := http.NewRequest(http.MethodGet, "http://"+loopback+":"+strconv.Itoa(port)+"/metrics", nil)
	if err != nil {
		return observed
	}
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := advancedProbe.Do(req)
	if err != nil {
		return observed
	}
	defer resp.Body.Close()
	var report struct {
		Effective settings `json:"native_effective"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&report) != nil {
		return observed
	}
	if current, err := b.activeRun(); err != nil || current != run || !supervisorLive(run) {
		return advancedObserved{}
	}
	if _, err := os.Stat(filepath.Join(run, "stop")); !os.IsNotExist(err) {
		return advancedObserved{}
	}
	for k, actual := range report.Effective {
		f := fieldObservation{Actual: actual, Target: rec.Advanced[k], Known: true, Note: "当前运行的 Strata／视觉读图器"}
		if rec.Advanced != nil && actual != f.Target &&
			!(k == "elastic" && f.Target == "自动") && !(k == "experts" && f.Target == "auto") {
			f.Failure = "运行值与本次加载请求不同；Control 可能回退或调整了此项"
		}
		observed.fields[k] = f
	}
	if e := readEvidence(dir, "thinking"); e.Run == rec.Run {
		observed.fields["thinking"] = e.Fields["thinking"]
	}
	return observed
}

func sameParameter(key, a, b string) bool {
	switch key {
	case "cfg", "threshold", "comfy":
		x, xerr := strconv.ParseFloat(a, 64)
		y, yerr := strconv.ParseFloat(b, 64)
		return xerr == nil && yerr == nil && x == y
	}
	return a == b
}

type parameterStatus struct {
	state          parameterState
	actual, target string
	reason         string
}

func assessParameter(fld parameter, image, supported, reset bool, draft, saved, problems settings,
	observed advancedObserved, applyFailure fieldObservation) parameterStatus {
	key := fld.key
	f, found := observed.fields[key]
	s := parameterStatus{actual: "未确认", target: displayParameter(draft[key]), reason: "尚无此项的运行证据"}
	if reset {
		s.target = "沿用原配置"
	}
	if !supported {
		s.target, s.reason = "不适用", "当前绑定不支持此参数"
		return s
	}
	if f.Known {
		s.actual = displayParameter(f.Actual)
	}
	if problem := problems[key]; problem != "" && !reset {
		s.state, s.reason = failedParameter, problem+"；请修改后再应用"
		return s
	}
	target := draft[key]
	if reset {
		target = fld.initial
	}
	if applyFailure.Failure != "" && applyFailure.Target == target {
		s.state, s.reason = failedParameter, applyFailure.Failure
		return s
	}
	parent, required := "", ""
	switch key {
	case "depth":
		parent, required = "method", "MTP"
	case "device", "tokens":
		parent, required = "vision", "开"
	case "threshold":
		parent, required = "wd", "开"
	}
	if parent != "" && draft[parent] != required {
		s.target, s.reason = "不适用", "此项依赖的功能已在草稿中关闭"
		return s
	}
	savedValue := saved[key]
	if saved == nil {
		savedValue = fld.initial
	}
	wait := "等待重新加载文字模型"
	if image || key == "thinking" {
		wait = "等待下次适用任务或请求"
	}
	launchField := !image && key != "thinking"
	switch {
	case reset && saved != nil, !reset && !sameParameter(key, target, savedValue):
		s.state, s.reason = pendingParameter, "草稿尚未应用；请应用后"+wait
	case launchField && !reset && saved == nil && observed.launch == nil && f.Known &&
		!sameParameter(key, target, f.Actual):
		s.state, s.reason = pendingParameter, "草稿将覆盖源配置；请应用后"+wait
	case launchField && observed.ready && saved == nil && observed.launch != nil:
		s.state, s.reason = pendingParameter, wait
	case launchField && observed.ready && saved != nil && !sameParameter(key, target, observed.launch[key]):
		if f.Known && sameParameter(key, target, f.Actual) {
			s.state, s.reason = activeParameter, "当前运行值已与设置一致"
		} else {
			s.state, s.reason = pendingParameter, wait
		}
	case found && (launchField || sameParameter(key, f.Target, target)):
		s.reason = f.Note
		switch {
		case f.Failure != "":
			recovery := "请核对设置后重新加载"
			if image || key == "thinking" {
				recovery = "请检查条件后重试"
			}
			s.state, s.reason = failedParameter, f.Failure+"；"+recovery
		case f.Overridden:
			// A client-supplied value cannot confirm that its default was used.
		case f.Known:
			s.state = activeParameter
		}
	case saved != nil && (image || !observed.ready || key == "thinking"):
		s.state, s.reason = pendingParameter, wait
	case image && found:
		s.state, s.reason = pendingParameter, wait
	case parent != "" && observed.fields[parent].Known && observed.fields[parent].Actual != required:
		s.reason = "运行中的依赖功能未开启"
	}
	return s
}

func displayParameter(value string) string {
	if value == "" {
		return "（空）"
	}
	return strings.ReplaceAll(value, "\x00", `\0`)
}

func parameterHelp(f parameter, s parameterStatus) string {
	singleLine := strings.NewReplacer("\x00", `\0`, "\r\n", " ", "\r", " ", "\n", " ", "\t", " ")
	preview := func(value string, limit int) string {
		value = singleLine.Replace(value)
		runes := []rune(value)
		if len(runes) > limit {
			return string(runes[:limit]) + "…"
		}
		return value
	}
	return fmt.Sprintf("%s · %s\r\n实际／最近确认：%s\r\n草稿／待生效：%s\r\n%s\r\n%s",
		f.label, parameterCaptions[s.state], preview(s.actual, 80), preview(s.target, 80), f.help, preview(s.reason, 160))
}

func (j imageJob) advancedValue(key string) string {
	if v, ok := j.Advanced[key]; ok {
		return v
	}
	for _, f := range imageParams {
		if f.key == key {
			return f.initial
		}
	}
	return ""
}

func imageGraphEvidence(job imageJob, graph map[string]imageNode, err error) map[string]fieldObservation {
	fields := map[string]fieldObservation{}
	add := func(key string, actual any, overridden bool, note string) {
		if actual == nil {
			return
		}
		f := fieldObservation{Target: job.advancedValue(key), Known: err == nil, Overridden: overridden, Note: note}
		if err == nil {
			f.Actual = fmt.Sprint(actual)
		} else if !overridden {
			f.Failure = "携带此值的绘图任务失败：" + err.Error()
		} else {
			return
		}
		fields[key] = f
	}
	sampler := graph["5"].Inputs
	for key, input := range map[string]string{"sampler": "sampler_name", "scheduler": "scheduler", "steps": "steps", "cfg": "cfg"} {
		add(key, sampler[input], false, "最近完成的 WAI 图像任务")
	}
	for _, field := range []struct {
		key   string
		value any
		flag  uint8
	}{{"width", graph["4"].Inputs["width"], defaultWidth},
		{"height", graph["4"].Inputs["height"], defaultHeight}, {"seed", sampler["seed"], defaultSeed}} {
		overridden, note := job.DefaultInputs&field.flag == 0, "最近完成的任务使用了此默认设置"
		if job.DefaultInputs&knownImageInputs == 0 {
			note = "旧任务未记录默认值是否被请求覆盖"
		} else if overridden {
			note = "最近任务由请求指定；默认值未验证"
		}
		add(field.key, field.value, overridden, note)
	}
	add("positive", job.advancedValue("positive"), false, "最近完成的任务使用的正向前缀")
	add("negative", job.advancedValue("negative"), false, "最近完成的任务使用的负向前缀")
	return fields
}
