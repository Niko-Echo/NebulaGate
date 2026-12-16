package main

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
)

var errHash = errors.New("校验失败：文件哈希不匹配，已阻止安装")

func writeReceipt(slot string, r release) error {
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(slot, "preview-release.json"), data, 0600)
}

func enginePayload(slot string, r release) string {
	if r.Engine == "basalt" {
		return filepath.Join(slot, "basalt-v"+r.Version+"-windows-x64")
	}
	return slot
}

func downloadClient() *http.Client {
	return &http.Client{
		Timeout: 90 * time.Minute,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			host := req.URL.Hostname()
			if req.URL.Scheme != "https" || req.URL.User != nil ||
				(req.URL.Port() != "" && req.URL.Port() != "443") || len(via) > 5 ||
				(host != "github.com" && host != "release-assets.githubusercontent.com" && host != "objects.githubusercontent.com") {
				return fmt.Errorf("发布下载重定向无效")
			}
			return nil
		},
	}
}

func fetchRelease(ctx context.Context, client *http.Client, home string, r release, report func(string, int)) error {
	parent := filepath.Join(home, "engines", r.Engine)
	target := filepath.Join(parent, r.Version)
	if _, err := os.Lstat(target); err == nil {
		return fmt.Errorf("版本目录已存在；未覆盖：%s", target)
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := os.MkdirAll(parent, 0700); err != nil {
		return err
	}
	stage, err := os.MkdirTemp(parent, ".staging-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.URL, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("发布下载返回 HTTP %d", resp.StatusCode)
	}
	if resp.ContentLength >= 0 && resp.ContentLength != r.Bytes {
		return fmt.Errorf("下载大小与发布目录不符")
	}
	archive := filepath.Join(stage, "archive")
	if err := verifyArchive(archive, resp.Body, r, report); err != nil {
		return err
	}
	report("正在解包并检查组件…", 100)
	slot := filepath.Join(stage, "payload")
	if err := os.Mkdir(slot, 0700); err != nil {
		return err
	}
	if err := unpack(ctx, archive, slot, r.Engine); err != nil {
		return err
	}
	payload := enginePayload(slot, r)
	if (r.Engine == "strata" && identifyStrata(payload) != r.Version) ||
		(r.Engine == "basalt" && identifyBasalt(payload) != r.Version) {
		return fmt.Errorf("解包组件与绑定版本不一致")
	}
	if err := writeReceipt(slot, r); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return publishDirectory(slot, target)
}

func verifyArchive(path string, body io.Reader, r release, report func(string, int)) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	hash := sha256.New()
	out := io.MultiWriter(file, hash)
	remaining := io.LimitReader(body, r.Bytes+1)
	var total int64
	next := time.Now()
	buf := make([]byte, 128<<10)
	for {
		n, readErr := remaining.Read(buf)
		if n > 0 {
			if _, err := out.Write(buf[:n]); err != nil {
				file.Close()
				return err
			}
			total += int64(n)
			if time.Now().After(next) {
				progress := int(min(100, total*100/r.Bytes))
				report(fmt.Sprintf("正在下载组件… %d%%（%d / %d MiB）", progress, total>>20, r.Bytes>>20), progress)
				next = time.Now().Add(250 * time.Millisecond)
			}
		}
		if readErr != nil {
			if readErr != io.EOF {
				file.Close()
				return readErr
			}
			break
		}
	}
	if err := file.Close(); err != nil {
		return err
	}
	report("正在校验文件完整性…", 100)
	if total != r.Bytes || fmt.Sprintf("%x", hash.Sum(nil)) != r.SHA256 {
		return errHash
	}
	return nil
}

// The archive is pinned before extraction; this additionally rejects links,
// device names, Windows stream syntax, duplicate files and expansion abuse.
func unpack(ctx context.Context, archive, dest, engine string) error {
	root, err := os.OpenRoot(dest)
	if err != nil {
		return err
	}
	defer root.Close()
	var total int64
	extract := func(name string, mode os.FileMode, size int64, reader io.Reader) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		name = strings.TrimSuffix(name, "/")
		if !validArchivePath(name) {
			return fmt.Errorf("组件归档包含不安全的路径：%q", name)
		}
		if mode.IsDir() {
			return root.MkdirAll(name, 0700)
		}
		if !mode.IsRegular() || size < 0 || size > (2<<30)-total {
			return fmt.Errorf("组件归档文件类型或解压大小无效")
		}
		total += size
		if err := root.MkdirAll(filepath.Dir(name), 0700); err != nil {
			return err
		}
		file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return err
		}
		count, copyErr := io.Copy(file, io.LimitReader(cancelReader{ctx, reader}, size+1))
		closeErr := file.Close()
		if count != size {
			return errors.Join(fmt.Errorf("组件归档文件大小不匹配"), copyErr, closeErr)
		}
		return errors.Join(copyErr, closeErr)
	}
	if engine == "basalt" {
		reader, err := zip.OpenReader(archive)
		if err != nil {
			return err
		}
		defer reader.Close()
		for _, entry := range reader.File {
			content, err := entry.Open()
			if err != nil {
				return err
			}
			err = extract(entry.Name, entry.Mode(), int64(entry.UncompressedSize64), content)
			content.Close()
			if err != nil {
				return err
			}
		}
		return nil
	}
	file, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer file.Close()
	z, err := gzip.NewReader(file)
	if err != nil {
		return err
	}
	defer z.Close()
	reader := tar.NewReader(z)
	for {
		entry, err := reader.Next()
		if err == io.EOF {
			_, err = io.Copy(io.Discard, cancelReader{ctx, z})
			return err
		}
		if err != nil {
			return err
		}
		mode := entry.FileInfo().Mode()
		if entry.Typeflag != tar.TypeReg && entry.Typeflag != tar.TypeDir {
			return fmt.Errorf("组件归档包含不支持的文件类型")
		}
		if err := extract(entry.Name, mode, entry.Size, reader); err != nil {
			return err
		}
	}
}

func validArchivePath(name string) bool {
	if !filepath.IsLocal(name) || strings.ContainsAny(name, "\\:") {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if part == "" || strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") ||
			strings.ContainsAny(part, "<>\"|?*") || strings.ContainsFunc(part, unicode.IsControl) {
			return false
		}
	}
	return true
}

type cancelReader struct {
	context.Context
	io.Reader
}

func (r cancelReader) Read(p []byte) (int, error) {
	if err := r.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(p)
}
