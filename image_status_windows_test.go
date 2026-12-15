package main

import "testing"

func TestHomeImageStatus(t *testing.T) {
	selected := homeChoices{WAI: true, Portable: true}
	available := portableImageAssets{weights: true, engine: true}
	for _, test := range []struct {
		name     string
		choices  homeChoices
		assets   portableImageAssets
		activity *imageCardActivity
		want     string
	}{
		{"no model", homeChoices{}, available, nil, "●  未选择图片模型"},
		{"no engine", homeChoices{WAI: true}, available, nil, "●  未选择图片引擎"},
		{"missing weights", selected, portableImageAssets{engine: true}, nil, "●  WAI v17 权重缺失"},
		{"missing engine", selected, portableImageAssets{weights: true}, nil, "●  ComfyUI 便携组件缺失"},
		{"on demand", selected, available, nil, "●  按需可用 · WAI v17"},
		{"queued", selected, available, &imageCardActivity{"queued", true}, "●  图片任务排队中… · WAI v17"},
		{"loading", selected, available, &imageCardActivity{"loading", true}, "●  模型加载中… · WAI v17"},
		{"live ready", selected, available, &imageCardActivity{"ready", true}, "●  引擎已就绪 · WAI v17"},
		{"generating", selected, available, &imageCardActivity{"generating", true}, "●  图片生成中… · WAI v17"},
		{"releasing", homeChoices{}, available, &imageCardActivity{"releasing", true}, "●  图片资源释放中… · WAI v17"},
		{"failed", selected, available, imageJobActivity([]imageSummary{{Phase: "failed", portable: true}}, nil), "●  上次图片任务失败 · WAI v17"},
		{"completed is idle", selected, available, imageJobActivity([]imageSummary{{Phase: "completed"}, {Phase: "failed"}}, nil), "●  按需可用 · WAI v17"},
		{"orphaned running is not ready", selected, available, imageJobActivity([]imageSummary{{Phase: "running"}}, nil), "●  按需可用 · WAI v17"},
		{"older job still queued", selected, available, imageJobActivity([]imageSummary{{Phase: "completed"}, {Phase: "queued", portable: true}}, nil), "●  图片任务排队中… · WAI v17"},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := imageStatusText(homeImageStatus(test.choices, test.assets, test.activity))
			if got != test.want {
				t.Errorf("got %q, want %q", got, test.want)
			}
		})
	}
}
