package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
)

// Keep the tsnet process separate from the Lite binary. The desktop owns
// its pipes and job directly; the standalone Python CLI remains compatible.
type shareFrame struct {
	Phase string `json:"phase"`
	URL   string `json:"url,omitempty"`
}

func (b backend) startManagedShare(port string, reauth bool) (*gatewayChild, error) {
	local, err := b.startNativeGateway(port)
	if err != nil {
		return nil, err
	}
	port = fmt.Sprint(local.native.port)
	base := filepath.Join(b.stateDir(), "gateway-"+port)
	lock, err := tryStateLock(base+".lock", true)
	if err != nil || lock == nil {
		local.stop()
		return nil, errors.New("无法独占共享状态")
	}
	ctx, cancel := context.WithCancel(context.Background())
	g := &gatewayChild{stopShare: cancel, local: local, done: make(chan struct{})}
	publish := func(frame shareFrame) error {
		gateway := shareFrame{"running", "http://" + local.native.Addr + "/v1"}
		if frame.Phase == "stopped" {
			gateway = shareFrame{Phase: "stopped"}
		}
		data, _ := json.Marshal(map[string]shareFrame{"gateway": gateway, "remote": frame})
		return atomicWrite(base+".json", data)
	}
	if err := publish(shareFrame{Phase: "waiting_for_model"}); err != nil {
		cancel()
		lock.Close()
		local.stop()
		return nil, err
	}
	go func() {
		defer close(g.done)
		defer lock.Close()
		defer cancel()
		go func() {
			select {
			case <-local.done:
				cancel()
			case <-ctx.Done():
			}
		}()
		tick := time.NewTicker(500 * time.Millisecond)
		defer tick.Stop()
		for ctx.Err() == nil {
			select {
			case <-ctx.Done():
				continue
			case <-tick.C:
			}
			p, e := readWakePolicy(b.stateDir(), false)
			if e != nil || p.Mode == "off" {
				target, _ := b.gatewayTarget()
				if target == 0 || target == local.native.port {
					continue
				}
			}
			if publish(shareFrame{Phase: "starting"}) == nil {
				g.runShare(ctx, b.shareCommand(port, reauth), publish)
			}
			if ctx.Err() == nil {
				if publish(shareFrame{Phase: "failed"}) == nil {
					<-ctx.Done()
				}
			}
			break
		}
		g.waitErr = errors.Join(local.stop(), publish(shareFrame{Phase: "stopped"}))
	}()
	return g, nil
}

func (b backend) shareCommand(port string, reauth bool) *exec.Cmd {
	args := []string{"-managed", "-gateway-port=" + port, "-hostname=native-launcher-preview", "-private-authorization"}
	if reauth {
		args = append(args, "-preview-reauth")
	}
	cmd := exec.Command(b.share, args...)
	cmd.Dir = filepath.Dir(b.share)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	userRoot := filepath.Join(b.home, "strata-user")
	cmd.Env = append(os.Environ(), "LOCALAPPDATA="+userRoot, "STRATA_COMPONENTS_DIR="+filepath.Join(userRoot, "components"))
	return cmd
}

func (g *gatewayChild) runShare(ctx context.Context, cmd *exec.Cmd, publish func(shareFrame) error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return
	}
	defer windows.CloseHandle(job)
	in, err := cmd.StdinPipe()
	if err != nil {
		return
	}
	defer in.Close()
	out, err := cmd.StdoutPipe()
	if err != nil {
		return
	}
	defer out.Close()
	if ctx.Err() != nil || cmd.Start() != nil {
		return
	}
	// -managed blocks on S. No network or authorization before job ownership.
	if bindOwnedJob(job, uint32(cmd.Process.Pid)) != nil {
		in.Close()
		cmd.Wait()
		return
	}
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		g.scanPrivate(out, publish)
	}()
	if ctx.Err() == nil {
		if _, err = in.Write([]byte{'S'}); err == nil {
			select {
			case <-ctx.Done():
			case <-readerDone:
			}
		}
	}
	in.Close()
	// Bound shutdown even when a helper keeps stdout open after stdin EOF.
	// Wait cannot race the stdout reader (exec.Cmd.Wait closes its pipes).
	done := make(chan struct{})
	go func() { <-readerDone; cmd.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(7 * time.Second):
		windows.TerminateJobObject(job, 1)
		<-done
	}
}

func (g *gatewayChild) scanPrivate(out io.Reader, publish func(shareFrame) error) {
	defer func() { g.mu.Lock(); g.loginURL = ""; g.mu.Unlock() }()
	r := bufio.NewReaderSize(out, 4096)
	phase := "starting"
	for {
		line, err := r.ReadSlice('\n')
		if err != nil {
			return
		}
		var event map[string]string
		if !uniqueJSON(line) || json.Unmarshal(line, &event) != nil {
			return
		}
		next, url, prompt := event["phase"], event["url"], event["authorization"]
		valid := false
		switch {
		case phase == "starting" && next == "awaiting_authorization" && len(event) == 1:
			valid = true
		case phase == "awaiting_authorization" && len(event) == 1 && len(prompt) <= 2048 && loginURL.MatchString(prompt):
			g.mu.Lock()
			g.loginURL = prompt
			g.mu.Unlock()
			continue
		case (phase == "starting" || phase == "awaiting_authorization") && next == "running" && len(event) == 2 && len(url) <= 2048 && shareEndpoint.MatchString(url):
			valid = true
		}
		g.mu.Lock()
		g.loginURL = ""
		g.mu.Unlock()
		if !valid {
			return
		}
		phase = next
		if publish(shareFrame{phase, url}) != nil {
			return
		}
	}
}
