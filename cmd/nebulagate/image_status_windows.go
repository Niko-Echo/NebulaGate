package main

import (
	"path/filepath"
	"strings"
)

type imageCardActivity struct {
	phase    string
	portable bool
}

func (s *imageSupervisor) setImageActivity(phase string, portable bool) {
	s.activity.Store(&imageCardActivity{phase: phase, portable: portable})
}

// Reuse the scheduler's job scan. Only the worker can report live readiness;
// persisted records can report a queue or a previous failure.
func (s *imageSupervisor) scanImageActivity() []imageSummary {
	jobs, err := listImageJobs(s.stateDir())
	s.activity.Store(imageJobActivity(jobs, err))
	return jobs
}

func imageJobActivity(jobs []imageSummary, err error) *imageCardActivity {
	if err != nil {
		return &imageCardActivity{phase: "unavailable"}
	}
	for _, job := range jobs {
		if job.Phase == "queued" {
			return &imageCardActivity{phase: "queued", portable: job.portable}
		}
	}
	if len(jobs) > 0 && jobs[0].Phase == "failed" {
		return &imageCardActivity{phase: "failed", portable: jobs[0].portable}
	}
	return nil
}

type portableImageAssets struct {
	weights, engine bool
	problem         string
}

func checkPortableImageAssets() portableImageAssets {
	cfg := portableConfig()
	return portableImageAssets{
		weights: regular(waiPath()),
		engine:  regular(cfg.Python) && regular(filepath.Join(cfg.Root, "main.py")),
	}
}

func (c homeChoices) imageName() string {
	if c.Checkpoint == "" {
		return "WAI v17"
	}
	return strings.TrimSuffix(filepath.Base(c.Checkpoint), filepath.Ext(c.Checkpoint))
}

func homeImageStatus(c homeChoices, assets portableImageAssets, activity *imageCardActivity) serviceStatus {
	modelName := c.imageName()
	idle := serviceStatus{Model: modelName}
	switch {
	case !c.WAI:
		idle = serviceStatus{Phase: "unselected", Model: "未选择图片模型"}
	case assets.problem != "":
		idle = serviceStatus{Phase: "missing", Model: assets.problem}
	case !assets.weights:
		idle = serviceStatus{Phase: "missing", Model: modelName + " 权重缺失"}
	case !c.Portable:
		idle = serviceStatus{Phase: "unselected", Model: "未选择图片引擎"}
	case !assets.engine:
		idle = serviceStatus{Phase: "missing", Model: "ComfyUI 便携组件缺失"}
	default:
		idle.Phase = "on_demand"
	}
	if activity == nil || activity.phase == "failed" &&
		(c.WAI != activity.portable || c.WAI && idle.Phase != "on_demand") {
		return idle
	}
	name := "ComfyUI"
	if activity.portable {
		name = modelName
	}
	return serviceStatus{Phase: activity.phase, Model: name}
}

func imageStatusText(status serviceStatus) string {
	var label string
	switch status.Phase {
	case "unselected", "missing":
		return "●  " + status.Model
	case "on_demand":
		label = "按需可用"
	case "ready":
		label = "引擎已就绪"
	case "queued":
		label = "图片任务排队中…"
	case "generating":
		label = "图片生成中…"
	case "releasing":
		label = "图片资源释放中…"
	case "failed":
		label = "上次图片任务失败"
	case "unavailable":
		return "●  图片任务状态不可用"
	default:
		label = phaseLabel(status.Phase)
	}
	return "●  " + label + " · " + status.Model
}

func (a *application) renderImageStatus() {
	var activity *imageCardActivity
	if a.imageWorker != nil {
		activity = a.imageWorker.activity.Load()
	}
	status := homeImageStatus(a.choices, a.imageAssets, activity)
	name := a.choices.imageName()
	if status.Model == name || status.Model == name+" 权重缺失" {
		if activity != nil && status.Phase != "missing" && status.Phase != "unselected" {
			status.Model = "ComfyUI 便携"
		} else {
			for _, m := range a.library.Models {
				if m.Engine == portableEngine && strings.EqualFold(m.Source, a.choices.imagePath()) {
					status.Model = a.library.display(m) + strings.TrimPrefix(status.Model, name)
					break
				}
			}
		}
	}
	if status != a.imageModel {
		a.imageModel = status
		a.text(imageModelStatus, imageStatusText(status))
	}
}
