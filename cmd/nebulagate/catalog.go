package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

type release struct {
	Engine, Version, URL, SHA256 string
	Bytes                        int64
}

const strataReleases = "https://github.com/Niko1221/Strata/releases/download/"
const basaltReleases = "https://github.com/jesdga95/basalt/releases/download/"

var releases = []release{
	{"strata", "0.1.74", strataReleases + "v0.2.26/strata-q4-lite-0.1.74-windows-x86_64-cuda-cuda13.tar.gz", "11ed1b77d2142d684bb708d76c8168f39290473fb99845c8091d799025c708dd", 590268886},
	{"strata", "0.1.77", strataReleases + "v0.2.29/strata-q4-lite-0.1.77-windows-x86_64-cuda-cuda13.tar.gz", "01fadbf3d2e33d00c9a1be936c80a99563525a59e82b1d6fd6141341fc52b808", 694765674},
	{"basalt", "0.7.0", basaltReleases + "v0.7.0/basalt-v0.7.0-windows-x64.zip", "b4df2485bdccb6a2c565d3b26e8a21a1f8f4ea3056ed4acd764a41fa07deb8b2", 113618484},
	{"basalt", "0.7.1", basaltReleases + "v0.7.1/basalt-v0.7.1-windows-x64.zip", "bc39b60e2929ca274f693b7c7a76e988698a052a37c36f90765d9bac1aebe65c", 113947537},
}

var basaltFolder = regexp.MustCompile(`(?i)^basalt-v(0\.7\.(?:0|[1-9][0-9]*))-windows-x64$`)
var basaltVersion = regexp.MustCompile(`^0\.7\.(?:0|[1-9][0-9]*)$`)

var basaltBinaryHashes = map[string]string{
	"0.7.0": "c9d42d81a71f35d9e44595df8992f3ec8c4dce7183936b02a25bfeff5d40368b",
	"0.7.1": "225294f893ab8b0832cd577948dd83bdd53524c8cb2ddf338ae844a332cc6450",
}

func validBinding(engine, version string) bool {
	switch engine {
	case "strata":
		return strataVersion.MatchString(version)
	case "basalt":
		return basaltVersion.MatchString(version)
	}
	return false
}

type installation struct {
	Engine, Version, Root, Origin string
}

func regular(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func readJSON(path string, target any) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	const limit = 4 << 20
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return err
	}
	if len(data) > limit {
		return fmt.Errorf("JSON 文件超过 4 MiB")
	}
	return json.Unmarshal([]byte(strings.TrimPrefix(string(data), "\ufeff")), target)
}

func identifyStrata(root string) string {
	var m struct {
		ID, Version, Platform, Backend, Variant string
	}
	if readJSON(filepath.Join(root, "engine-component.json"), &m) != nil ||
		m.ID != "strata-q4-lite" || m.Platform != "windows-x86_64" ||
		m.Backend != "cuda" || m.Variant != "cuda13" || !validBinding("strata", m.Version) {
		return ""
	}
	for _, name := range []string{"strata.exe", "strata-q4-lite.exe", "cublas64_13.dll", "cublasLt64_13.dll"} {
		if !regular(filepath.Join(root, name)) {
			return ""
		}
	}
	return m.Version
}

func sha256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	_, err = io.Copy(h, f)
	return fmt.Sprintf("%x", h.Sum(nil)), err
}

func identifyBasalt(root string) string {
	binary := filepath.Join(root, "bin", "basalt.exe")
	if !regular(binary) || !regular(filepath.Join(root, "serve", "server.py")) {
		return ""
	}
	match := basaltFolder.FindStringSubmatch(filepath.Base(root))
	digest, err := sha256File(binary)
	if err != nil {
		return ""
	}
	for version, hash := range basaltBinaryHashes {
		if digest == hash {
			if len(match) == 0 || match[1] == version {
				return version
			}
			return ""
		}
	}
	if len(match) > 0 && basaltBinaryHashes[match[1]] == "" {
		// Later 0.7.x releases do not have pins in this preview's catalog.
		return match[1]
	}
	return ""
}

type engineRoot struct {
	path, engine string
}

func discover(home string, roots []engineRoot) []installation {
	var found []installation
	add := func(engine, path, origin string) {
		identify := identifyStrata
		if engine == "basalt" {
			identify = identifyBasalt
		}
		if version := identify(path); version != "" && !slices.ContainsFunc(found, func(item installation) bool {
			return item.Engine == engine && strings.EqualFold(item.Root, path)
		}) {
			found = append(found, installation{engine, version, path, origin})
		}
	}
	for _, v := range imported(home) {
		if filepath.IsAbs(v.Root) && (v.Engine == "strata" || v.Engine == "basalt") {
			add(v.Engine, v.Root, "本地导入")
		}
	}
	for _, r := range catalogVersions() {
		path := filepath.Join(home, "engines", r.Engine, r.Version)
		// Only the staged exact slot is eligible.
		var receipt release
		if readJSON(filepath.Join(path, "preview-release.json"), &receipt) == nil && receipt == r {
			add(r.Engine, enginePayload(path, r), "预览缓存")
		}
	}
	for _, family := range []string{"strata", "basalt"} {
		parent := filepath.Join(home, "engines", family)
		dirs, _ := os.ReadDir(parent)
		for _, d := range dirs {
			if !d.IsDir() || !validBinding(family, d.Name()) {
				continue
			}
			path := filepath.Join(parent, d.Name())
			var r release
			if readJSON(filepath.Join(path, "preview-release.json"), &r) != nil || r.Engine != family || r.Version != d.Name() || !digestRE.MatchString("sha256:"+r.SHA256) {
				continue
			}
			if slices.ContainsFunc(catalogVersions(), func(x release) bool { return x.Engine == family && x.Version == d.Name() }) {
				continue
			}
			payload := enginePayload(path, r)
			if family == "strata" && identifyStrata(payload) == r.Version || family == "basalt" && identifyBasalt(payload) == r.Version {
				add(family, payload, "已下载")
			}
		}
	}
	for _, root := range roots {
		add(root.engine, root.path, "本机复用")
		children, _ := os.ReadDir(root.path)
		for _, child := range children {
			// Only walk engine-shaped directories; never traverse model storage.
			name := child.Name()
			if child.IsDir() && ((root.engine == "basalt" && basaltFolder.MatchString(name)) ||
				(root.engine == "strata" && strings.HasSuffix(name, "-windows-x86_64-cuda-cuda13"))) {
				add(root.engine, filepath.Join(root.path, name), "本机复用")
			}
		}
	}
	return found
}

type model struct {
	Name, Source, Engine, Version string
}

type library struct {
	Models    []model
	Names     map[string]string `json:",omitempty"`
	HideWAI   bool              `json:",omitempty"`
	Preferred map[string]string `json:",omitempty"`
}

func openLibrary(path string) (library, error) {
	var value library
	err := readJSON(path, &value)
	if os.IsNotExist(err) {
		return value, nil
	}
	if err != nil {
		return value, err
	}
	for _, item := range value.Models {
		if item.Engine == portableEngine && item.Version == portableVersion && validCheckpoint(item.Source) && item.Name != "" {
			continue
		}
		if item.Name != "" && filepath.IsAbs(item.Source) && item.Version == "" && (item.Engine == "gguf" || item.Engine == "strata" || item.Engine == "basalt") {
			continue
		}
		if !validBinding(item.Engine, item.Version) || !filepath.IsAbs(item.Source) || item.Name == "" {
			return value, fmt.Errorf("模型库包含无效的版本绑定")
		}
	}
	return value, nil
}

func inspectSource(path string) (model, error) {
	var doc struct {
		ModelName string `json:"model_name"`
		Args      []string
		Exe       string
		Models    []struct{ Model, Alias string }
	}
	if err := readJSON(path, &doc); err != nil {
		return model{}, err
	}
	if len(doc.Models) > 0 && strings.TrimSpace(doc.Models[0].Model) != "" {
		first := doc.Models[0]
		name := first.Alias
		if name == "" {
			base := filepath.Base(first.Model)
			name = strings.TrimSuffix(base, filepath.Ext(base))
		}
		return model{Name: name, Source: path, Engine: "basalt"}, nil
	}
	if strings.TrimSpace(doc.ModelName) != "" && doc.Args != nil {
		if _, err := strataExecutable(doc.Exe); err != nil {
			return model{}, err
		}
		return model{Name: doc.ModelName, Source: path, Engine: "strata"}, nil
	}
	return model{}, fmt.Errorf("请选择现有的 Strata 或 Basalt 模型 JSON")
}

func strataExecutable(reference string) (string, error) {
	switch strings.ToLower(reference) {
	case "component:strata-q4-lite":
		return "strata.exe", nil
	case "component:strata-q4-lite/strata-q4-lite":
		return "strata-q4-lite.exe", nil
	}
	switch name := strings.ToLower(filepath.Base(reference)); name {
	case "strata.exe", "strata-q4-lite.exe":
		return name, nil
	}
	return "", fmt.Errorf("此预览仅支持 Strata q4-lite（CUDA 13）配置")
}

func (l library) save(path string) error {
	data, err := json.MarshalIndent(l, "", "  ")
	if err != nil {
		return err
	}
	if len(data) > 4<<20 {
		return fmt.Errorf("模型库超过 4 MiB")
	}
	return atomicWrite(path, data)
}

func resolveEngine(found []installation, item model) (installation, bool) {
	for _, engine := range found {
		if engine.Engine == item.Engine && engine.Version == item.Version {
			return engine, true
		}
	}
	return installation{}, false
}
