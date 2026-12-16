package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

const refreshOfficial = 3610

var catalogLock sync.Mutex
var extra []release

func catalogVersions() []release {
	catalogLock.Lock()
	defer catalogLock.Unlock()
	return append(slices.Clone(releases), extra...)
}

var strataVersion = regexp.MustCompile(`^0\.1\.(0|[1-9][0-9]{0,4})$`)
var digestRE = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)
var tagRE = regexp.MustCompile(`^v?[0-9]+\.[0-9]+\.[0-9]+$`)

type officialPage []struct {
	Tag               string `json:"tag_name"`
	Draft, Prerelease bool
	Assets            []struct {
		Name, Digest string
		Size         int64
	}
}

type officialSource struct {
	repo, engine, prefix, suffix, downloads string
}

var officialSources = [...]officialSource{
	{"Niko1221/Strata", "strata", "strata-q4-lite-", "-windows-x86_64-cuda-cuda13.tar.gz", strataReleases},
	{"jesdga95/basalt", "basalt", "basalt-v", "-windows-x64.zip", basaltReleases},
}

func (s officialSource) matching(rows officialPage) (matches []release, incompatible, unverified int) {
	for _, row := range rows {
		if row.Draft || row.Prerelease || !tagRE.MatchString(row.Tag) {
			continue
		}
		for _, asset := range row.Assets {
			version, prefixOK := strings.CutPrefix(asset.Name, s.prefix)
			version, suffixOK := strings.CutSuffix(version, s.suffix)
			// Strata's GUI release tag and q4-lite component version are independent.
			if !prefixOK || !suffixOK || !validBinding(s.engine, version) ||
				s.engine == "basalt" && strings.TrimPrefix(row.Tag, "v") != version {
				incompatible++
				continue
			}
			if !digestRE.MatchString(asset.Digest) || asset.Size <= 0 || asset.Size > 4<<30 {
				unverified++
				continue
			}
			matches = append(matches, release{s.engine, version, s.downloads + row.Tag + "/" + asset.Name,
				strings.TrimPrefix(asset.Digest, "sha256:"), asset.Size})
		}
	}
	return matches, incompatible, unverified
}

func officialVersions(source officialSource) ([]release, error) {
	c := &http.Client{
		Timeout: 12 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if req.URL.Scheme != "https" || req.URL.Host != "api.github.com" || req.URL.User != nil || len(via) > 3 {
				return fmt.Errorf("官方 API 重定向无效")
			}
			return nil
		},
	}
	var out []release
	incompatible, unverified := 0, 0
	for page := 1; page <= 10; page++ {
		res, err := c.Get(fmt.Sprintf("https://api.github.com/repos/%s/releases?per_page=100&page=%d", source.repo, page))
		if err != nil {
			return nil, fmt.Errorf("网络错误：%w", err)
		}
		if res.StatusCode != http.StatusOK {
			res.Body.Close()
			if res.StatusCode == http.StatusTooManyRequests || res.StatusCode == http.StatusForbidden && res.Header.Get("X-RateLimit-Remaining") == "0" {
				return nil, fmt.Errorf("GitHub 匿名 API 已限流（HTTP %d），请稍后重试", res.StatusCode)
			}
			return nil, fmt.Errorf("GitHub 发布接口返回 HTTP %d", res.StatusCode)
		}
		var rows officialPage
		err = json.NewDecoder(io.LimitReader(res.Body, 24<<20)).Decode(&rows)
		res.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("JSON 解析：%w", err)
		}
		list, skipped, unsigned := source.matching(rows)
		out = append(out, list...)
		incompatible += skipped
		unverified += unsigned
		if len(rows) < 100 {
			break
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("无兼容的正式发布包（需匹配 %s<版本>%s；资源不匹配 %d 项，缺有效 SHA-256 或大小 %d 项）",
			source.prefix, source.suffix, incompatible, unverified)
	}
	return out, nil
}
func (a *application) refreshOfficial() {
	a.work("正在查询官方发布版本…", func() (string, error) {
		var parts []string
		failed := false
		for _, source := range officialSources {
			name := engineLabel(source.engine)
			list, err := officialVersions(source)
			if err != nil {
				failed = true
				parts = append(parts, name+"："+err.Error())
				continue
			}
			n := 0
			catalogLock.Lock()
			for _, r := range list {
				same := func(x release) bool { return x.Engine == r.Engine && x.Version == r.Version }
				if !slices.ContainsFunc(releases, same) && !slices.ContainsFunc(extra, same) {
					extra = append(extra, r)
					n++
				}
			}
			catalogLock.Unlock()
			if n == 0 {
				parts = append(parts, name+"：无新增兼容版本")
			} else {
				parts = append(parts, fmt.Sprintf("%s：新增 %d 个", name, n))
			}
		}
		found := discover(a.home, a.roots)
		a.queue(func() { a.engines = found; a.renderEngines() })
		if failed {
			return "", fmt.Errorf("官方版本刷新未全部完成，仍可使用已有版本。\n\n%s", strings.Join(parts, "\n"))
		}
		return strings.Join(parts, "；"), nil
	})
}
func folder(owner uintptr) string {
	shell := syscall.NewLazyDLL("shell32.dll")
	ole := syscall.NewLazyDLL("ole32.dll")
	flags := uint32(1) // BIF_RETURNONLYFSDIRS
	if hr, _, _ := ole.NewProc("OleInitialize").Call(0); int32(hr) >= 0 {
		defer ole.NewProc("OleUninitialize").Call()
		flags |= 0x40 // BIF_NEWDIALOGSTYLE requires an initialized STA.
	}
	var path, display [260]uint16
	info := struct {
		owner, root uintptr
		display     *uint16
		title       *uint16
		flags       uint32
		cb, param   uintptr
		img         int32
	}{owner: owner, display: &display[0], title: utf16("选择引擎目录"), flags: flags}
	id, _, _ := shell.NewProc("SHBrowseForFolderW").Call(uintptr(unsafe.Pointer(&info)))
	if id == 0 {
		return ""
	}
	defer ole.NewProc("CoTaskMemFree").Call(id)
	shell.NewProc("SHGetPathFromIDListW").Call(id, uintptr(unsafe.Pointer(&path[0])))
	return syscall.UTF16ToString(path[:])
}
