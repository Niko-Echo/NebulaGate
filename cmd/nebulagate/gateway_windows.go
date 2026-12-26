package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const loopback = "127.0.0.1"

var runID = regexp.MustCompile(`^[0-9a-f]{32}$`)
var shareEndpoint = regexp.MustCompile(`^https://(?:[a-z0-9-]+\.)+ts\.net/v1$`)

func (b backend) activeRun() (string, error) {
	var record struct{ Run string }
	err := readJSON(filepath.Join(b.stateDir(), "active.json"), &record)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !runID.MatchString(record.Run) {
		return "", fmt.Errorf("无效的模型运行记录")
	}
	return filepath.Join(b.stateDir(), record.Run), nil
}

// Match the bridge's LockFileEx protocol: lock byte 0 until the handle closes.
// A nil file with no error means the lock is already held incompatibly.
func tryStateLock(path string, exclusive bool) (*os.File, error) {
	mode, flags := os.O_RDONLY, uintptr(1) // LOCKFILE_FAIL_IMMEDIATELY
	if exclusive {
		mode, flags = os.O_RDWR|os.O_CREATE, flags|2
	}
	file, err := os.OpenFile(path, mode, 0600)
	if err != nil {
		return nil, err
	}
	var offset syscall.Overlapped
	ok, _, err := kernel.NewProc("LockFileEx").Call(file.Fd(), flags, 0, 1, 0, pointer(&offset))
	if ok != 0 {
		return file, nil
	}
	file.Close()
	if err == syscall.Errno(33) { // ERROR_LOCK_VIOLATION
		return nil, nil
	}
	return nil, err
}

func gatewayPhases(local, remote string) gatewayStatus {
	return gatewayStatus{Gateway: serviceStatus{Phase: local}, Remote: serviceStatus{Phase: remote}}
}

// The desktop share owner or standalone CLI holds this lock through shutdown.
// A JSON file left on disk after that lock is released is not live status.
func (b backend) bridgeGatewayStatus(port string) gatewayStatus {
	lockPath := filepath.Join(b.stateDir(), "gateway-"+port+".lock")
	checkLock := func() (bool, error) {
		lock, err := tryStateLock(lockPath, false)
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		if lock != nil {
			return false, lock.Close()
		}
		return err == nil, err
	}
	live, err := checkLock()
	if err != nil {
		return gatewayPhases("unavailable", "unavailable")
	}
	if !live {
		return gatewayPhases("stopped", "stopped")
	}

	var record struct {
		Gateway, Remote struct{ Phase, URL string }
	}
	path := filepath.Join(b.stateDir(), "gateway-"+port+".json")
	for attempt := 0; ; attempt++ {
		err = readJSON(path, &record)
		if !errors.Is(err, syscall.Errno(32)) || attempt == 7 { // ERROR_SHARING_VIOLATION
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	live, lockErr := checkLock()
	if lockErr != nil {
		return gatewayPhases("unavailable", "unavailable")
	}
	if !live {
		return gatewayPhases("stopped", "stopped")
	}
	if errors.Is(err, os.ErrNotExist) || err == nil && record.Gateway.Phase == "stopped" && record.Remote.Phase == "stopped" {
		// The previous stopped record can remain until the new writer publishes.
		return gatewayPhases("starting", "starting")
	}
	localURL := "http://" + net.JoinHostPort(loopback, port) + "/v1"
	if err != nil || record.Gateway.Phase != "running" || record.Gateway.URL != localURL {
		return gatewayPhases("unavailable", "unavailable")
	}
	status := gatewayStatus{Gateway: serviceStatus{Phase: "running", URL: localURL}}
	switch record.Remote.Phase {
	case "disabled", "waiting_for_model", "starting", "awaiting_authorization", "failed":
		status.Remote.Phase = record.Remote.Phase
	case "running":
		if len(record.Remote.URL) <= 2048 && shareEndpoint.MatchString(record.Remote.URL) {
			status.Remote = serviceStatus{Phase: "running", URL: record.Remote.URL}
		}
	}
	if status.Remote.Phase == "" {
		status.Remote.Phase = "unavailable"
	}
	return status
}

func (b backend) gatewayStatus(child *gatewayChild, port string) gatewayStatus {
	if child == nil {
		return b.bridgeGatewayStatus(port)
	}
	select {
	case <-child.done:
		return b.bridgeGatewayStatus(port)
	default:
	}
	if child.native != nil {
		status := gatewayPhases("running", "disabled")
		status.Gateway.URL = "http://" + child.native.Addr + "/v1"
		return status
	}
	status := b.bridgeGatewayStatus(port)
	if status.Gateway.Phase == "stopped" {
		select {
		case <-child.done:
		default:
			return gatewayPhases("starting", "starting")
		}
	}
	return status
}

func supervisorLive(run string) bool {
	lock, err := tryStateLock(filepath.Join(run, "live.lock"), false)
	if lock != nil {
		lock.Close()
	}
	return err == nil && lock == nil
}

func readBearer(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	key, err := io.ReadAll(io.LimitReader(file, 44))
	if err != nil {
		return "", err
	}
	if !bearerKey.Match(key) {
		return "", fmt.Errorf("无效的预览密钥文件")
	}
	return string(key), nil
}

func (b backend) gatewayKey() (string, error) {
	state := b.stateDir()
	if err := os.MkdirAll(state, 0700); err != nil {
		return "", err
	}
	lock, err := tryStateLock(filepath.Join(state, "control.lock"), true)
	if err != nil {
		return "", err
	}
	if lock == nil {
		return "", fmt.Errorf("模型后台忙，请重试启动网关")
	}
	defer lock.Close()
	path := filepath.Join(state, "gateway.key")
	key, err := readBearer(path)
	if !errors.Is(err, os.ErrNotExist) {
		return key, err
	}
	var secret [32]byte
	rand.Read(secret[:])
	key = base64.RawURLEncoding.EncodeToString(secret[:])
	return key, atomicWrite(path, []byte(key))
}

func (b backend) gatewayTarget() (port int, key string) {
	port, key, _, _ = b.gatewayChatTarget()
	return
}

func (b backend) gatewayChatTarget() (port int, key string, textOnly, vision bool) {
	port, key, name, vision := b.readyChatTarget()
	return port, key, name != "" && !vision, vision
}

// Resolve identity and credentials under one lock, never from a client alias
// or a previous run's last-ready record.
func (b backend) readyChatTarget() (port int, key, name string, vision bool) {
	lock, err := tryStateLock(filepath.Join(b.stateDir(), "control.lock"), false)
	if err != nil || lock == nil {
		return 0, "", "", false
	}
	defer lock.Close()
	run, err := b.activeRun()
	if err != nil || run == "" || !supervisorLive(run) {
		return 0, "", "", false
	}
	var state struct {
		Phase, Backend, Model string
		Vision                bool
		Port                  int
	}
	if readJSON(filepath.Join(run, "status.json"), &state) != nil ||
		state.Phase != "ready" || state.Port < 1 || state.Port > 65535 {
		return 0, "", "", false
	}
	keyDir := b.stateDir()
	switch state.Backend {
	case "basalt":
		keyDir = run
	case "strata", "":
	default:
		return 0, "", "", false
	}
	key, err = readBearer(filepath.Join(keyDir, "api.key"))
	if err != nil {
		return 0, "", "", false
	}
	if _, err := os.Stat(filepath.Join(run, "stop")); !errors.Is(err, os.ErrNotExist) || !supervisorLive(run) {
		return 0, "", "", false
	}
	return state.Port, key, strings.TrimSpace(state.Model), state.Vision
}

type nativeGateway struct {
	wakeApp *application
	*http.Server
	backend
	key        string
	port       int
	transport  *http.Transport
	mcpCalls   sync.Map
	imageModel string
	refs       referenceCache
	worker     *imageSupervisor
}

func (b backend) startNativeGateway(port string) (*gatewayChild, error) {
	listen := net.ListenConfig{Control: func(_, _ string, conn syscall.RawConn) error {
		var optionErr error
		if err := conn.Control(func(fd uintptr) {
			const exclusiveAddressUse = -5 // SO_EXCLUSIVEADDRUSE on Windows
			optionErr = syscall.SetsockoptInt(syscall.Handle(fd), syscall.SOL_SOCKET, exclusiveAddressUse, 1)
		}); err != nil {
			return err
		}
		return optionErr
	}}
	listener, err := listen.Listen(context.Background(), "tcp4", net.JoinHostPort(loopback, port))
	if err != nil {
		return nil, errors.New("无法监听本机网关端口，请检查端口是否被占用")
	}
	key, err := b.gatewayKey()
	if err != nil {
		listener.Close()
		return nil, errors.New("无法准备本机网关密钥，请检查设置目录或稍后重试")
	}
	g := &nativeGateway{backend: b, key: key, port: listener.Addr().(*net.TCPAddr).Port,
		imageModel: os.Getenv("NATIVE_QWEN_IMAGE_MODEL"),
		transport: &http.Transport{
			DialContext:           (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
			ResponseHeaderTimeout: 5 * time.Minute,
			IdleConnTimeout:       30 * time.Second,
			DisableCompression:    true,
		},
	}
	if app != nil && app.backend.home == b.home {
		g.worker = app.imageWorker
		g.wakeApp = app
	}
	g.Server = &http.Server{
		Addr: listener.Addr().String(), Handler: http.HandlerFunc(g.forward),
		ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 30 * time.Second,
		MaxHeaderBytes: 32 << 10, ErrorLog: log.New(io.Discard, "", 0),
	}
	child := &gatewayChild{native: g, done: make(chan struct{})}
	go func() {
		err := g.Serve(listener)
		if !errors.Is(err, http.ErrServerClosed) {
			child.waitErr = err
		}
		g.transport.CloseIdleConnections()
		close(child.done)
	}()
	return child, nil
}

func gatewayError(w http.ResponseWriter, code int, message string) {
	if code == http.StatusUnauthorized {
		w.Header().Set("WWW-Authenticate", "Bearer")
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"message": message}})
}

func (g *nativeGateway) forward(w http.ResponseWriter, r *http.Request) {
	host, port := strings.ToLower(r.Host), strconv.Itoa(g.port)
	if host != loopback && host != "localhost" && host != loopback+":"+port && host != "localhost:"+port {
		gatewayError(w, http.StatusBadRequest, "A loopback host is required.")
		return
	}
	auth := r.Header.Values("Authorization")
	var parts []string
	if len(auth) == 1 {
		parts = strings.Fields(auth[0])
	}
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") ||
		subtle.ConstantTimeCompare([]byte(parts[1]), []byte(g.key)) != 1 {
		gatewayError(w, http.StatusUnauthorized, "Invalid gateway bearer key.")
		return
	}
	// Image backend routes are dispatched before the model-target check:
	// image jobs work with or without a live model.
	if r.RequestURI == "/mcp" {
		g.serveMCP(w, r)
		return
	}
	if g.serveImages(w, r) {
		return
	}
	if r.Method == http.MethodGet && r.RequestURI == "/v1/wake/status" {
		g.serveWakeStatus(w, r)
		return
	}
	if !(r.Method == http.MethodGet && r.RequestURI == "/v1/models") &&
		!(r.Method == http.MethodPost && r.RequestURI == "/v1/chat/completions") {
		gatewayError(w, http.StatusNotFound, "Gateway route not found.")
		return
	}
	if r.Method == http.MethodPost && (len(r.TransferEncoding) != 0 || r.Header.Get("Content-Length") == "" || r.ContentLength < 0) {
		if a := g.wakeApp; a != nil && a.wake.listener.Load() == g {
			if p, _, _, _ := g.gatewayChatTarget(); p == 0 && g.remotePeer(r.RemoteAddr) {
				a.wake.record(time.Now(), wakeLength, false)
			}
		}
		gatewayError(w, http.StatusBadRequest, "A valid Content-Length is required.")
		return
	}
	var proceed bool
	if r.Method == http.MethodPost {
		defer slots.activity.begin()()
	}
	w, proceed = g.coldChat(w, r)
	if !proceed {
		return
	}
	// Hold through the last streamed byte. Image polling and cancellation
	// never take this lease, even during an exclusive transition.
	if slots.draining.Load() || !slots.requests.TryRLock() {
		w.Header().Set("Retry-After", "2")
		gatewayError(w, 503, "Model transition in progress.")
		return
	}
	release := sync.OnceFunc(slots.requests.RUnlock)
	defer release()
	upstreamPort, key, textOnly, vision := g.gatewayChatTarget()
	if upstreamPort == 0 || upstreamPort == g.port {
		gatewayError(w, http.StatusServiceUnavailable, "No ready managed backend.")
		return
	}
	if r.Method == http.MethodPost {
		if vision && !g.visionChat(w, r) {
			return
		}
		if textOnly && !g.rewriteImageEchoes(w, r) {
			return
		}
		if g.imageChat(w, r, upstreamPort, key, release) {
			return
		}
	}
	proxy := httputil.ReverseProxy{
		Transport: g.transport, FlushInterval: -1, ErrorLog: g.ErrorLog,
		Rewrite: func(req *httputil.ProxyRequest) {
			req.Out.URL.Scheme = "http"
			req.Out.URL.Host = net.JoinHostPort(loopback, strconv.Itoa(upstreamPort))
			req.Out.Host = req.Out.URL.Host
			req.Out.Header = http.Header{"Authorization": {"Bearer " + key}}
			req.Out.Trailer = nil
			if r.Method == http.MethodGet {
				req.Out.Body, req.Out.ContentLength, req.Out.TransferEncoding = nil, 0, nil
			} else {
				contentType := r.Header.Get("Content-Type")
				if contentType == "" {
					contentType = "application/json"
				}
				req.Out.Header.Set("Content-Type", contentType)
			}
		},
		ModifyResponse: func(resp *http.Response) error {
			if resp.StatusCode == http.StatusSwitchingProtocols {
				return fmt.Errorf("unexpected upstream protocol upgrade")
			}
			recordThinking(r, resp.StatusCode)
			headers := make(http.Header)
			for _, name := range []string{"Content-Type", "Content-Encoding", "Content-Length"} {
				if value := resp.Header.Get(name); value != "" {
					headers.Set(name, value)
				}
			}
			resp.Header, resp.Trailer = headers, nil
			resp.Header.Set("Cache-Control", "no-store")
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			recordThinking(r, http.StatusBadGateway)
			gatewayError(w, http.StatusBadGateway, "Managed backend request failed.")
		},
	}
	proxy.ServeHTTP(w, r)
}
