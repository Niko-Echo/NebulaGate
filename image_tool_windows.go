package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/windows"
)

// A local tool runner can pipe JSON to create and read the output bytes later.
// The model never receives a key, an arbitrary fetch URL, or filesystem access.
func imageTool(args []string, in io.Reader, out io.Writer) error {
	dir, err := os.UserCacheDir()
	if err != nil {
		return err
	}
	key, err := readBearer(filepath.Join(dir, "NativeLauncherPreview", "backend", ".state", "gateway.key"))
	if err != nil {
		return errors.New("gateway key unavailable")
	}
	// Do not send a stored key to a process that merely occupies the port.
	h, _, _ := user.NewProc("FindWindowW").Call(str(className), 0)
	var pid uint32
	user.NewProc("GetWindowThreadProcessId").Call(h, pointer(&pid))
	p, e := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if e != nil {
		return errors.New("preview launcher unavailable")
	}
	defer windows.CloseHandle(p)
	var name [32768]uint16
	size := uint32(len(name))
	exe, e := os.Executable()
	if e != nil || windows.QueryFullProcessImageName(p, 0, &name[0], &size) != nil || !strings.EqualFold(exe, windows.UTF16ToString(name[:size])) {
		return errors.New("preview launcher identity mismatch")
	}
	port, _ := strconv.Atoi(gatewayPort)
	transport := ownedTransport(pid, port)
	defer transport.CloseIdleConnections()
	return runImageTool("http://"+loopback+":"+gatewayPort, key, args, in, out, transport)
}

func invokeImageTool(base, key string, args []string, in io.Reader, out io.Writer) error {
	return runImageTool(base, key, args, in, out, &http.Transport{DisableKeepAlives: true})
}

func runImageTool(base, key string, args []string, in io.Reader, out io.Writer, transport http.RoundTripper) error {
	method, path := http.MethodGet, "/v1/images"
	var body io.Reader
	if len(args) == 1 && args[0] == "create" {
		method = http.MethodPost
		data, err := io.ReadAll(io.LimitReader(in, imageMaxRequestBody+1))
		if err != nil || len(data) > imageMaxRequestBody {
			return errors.New("invalid image input")
		}
		body = bytes.NewReader(data)
	} else if len(args) == 2 && imageJobID.MatchString(args[1]) && (args[0] == "status" || args[0] == "output" || args[0] == "cancel") {
		path += "/" + args[1]
		if args[0] != "status" {
			path += "/" + args[0]
		}
		if args[0] == "cancel" {
			method = http.MethodPost
		}
	} else {
		return errors.New("usage: --image-tool create | status ID | output ID | cancel ID")
	}
	req, err := http.NewRequest(method, base+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := http.Client{Timeout: 30 * time.Second, CheckRedirect: noRedirect, Transport: transport}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 && resp.StatusCode != 202 {
		return fmt.Errorf("image gateway: HTTP %d", resp.StatusCode)
	}
	_, err = io.Copy(out, io.LimitReader(resp.Body, imageMaxViewBytes))
	return err
}
