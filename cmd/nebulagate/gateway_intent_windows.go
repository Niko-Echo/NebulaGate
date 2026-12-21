package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

const gatewayIntentFile = "gateway-intent-v1"

// Running is the user's startup preference. Share is the selected mode for
// the next start, even when Running is false. Neither field is live status.
type gatewayIntent struct {
	Running bool
	Share   bool
}

func readGatewayIntent(dir string) (gatewayIntent, error) {
	invalid := errors.New("无法读取网关设置，已默认关闭网关和远程共享")
	file, err := os.Open(filepath.Join(dir, gatewayIntentFile))
	if errors.Is(err, os.ErrNotExist) {
		return gatewayIntent{}, nil
	}
	if err != nil {
		return gatewayIntent{}, invalid
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, 64))
	if err != nil {
		return gatewayIntent{}, invalid
	}
	switch string(data) {
	case "gateway=false\nsharing=false\n":
		return gatewayIntent{}, nil
	case "gateway=false\nsharing=true\n":
		return gatewayIntent{Share: true}, nil
	case "gateway=true\nsharing=false\n":
		return gatewayIntent{Running: true}, nil
	case "gateway=true\nsharing=true\n":
		return gatewayIntent{Running: true, Share: true}, nil
	default:
		return gatewayIntent{}, invalid
	}
}

func (intent gatewayIntent) save(dir string) error {
	failed := errors.New("无法保存网关设置，重启仍使用原设置，请重试")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return failed
	}
	path := filepath.Join(dir, gatewayIntentFile)
	data := fmt.Appendf(nil, "gateway=%t\nsharing=%t\n", intent.Running, intent.Share)
	if err := atomicWrite(path, data); err != nil {
		return failed
	}
	return nil
}

func (intent gatewayIntent) restore(b backend, port string) (*gatewayChild, error) {
	if !intent.Running {
		return nil, nil
	}
	return b.startGateway(port, intent.Share)
}

func (a *application) applyGatewayStart(child *gatewayChild) {
	a.child = child
	a.wake.listener.Store(nil)
	if !a.closing && a.gatewayIntent.Running && a.gatewayIntent.Share && child != nil && child.local != nil {
		a.wake.listener.Store(child.local.native)
	}
	if child == nil {
		a.gateway = gatewayPhases("failed", "stopped")
	} else {
		a.gateway = gatewayPhases("starting", "starting")
	}
	a.renderStatus()
}

func (a *application) toggleGateway() {
	next := a.gatewayIntent
	if a.child != nil || next.Running {
		next.Running = false
		a.changeGatewayIntent(next, "")
	} else if a.canStartGateway() {
		next.Running = true
		a.changeGatewayIntent(next, gatewayPort)
	}
}

func (a *application) canToggleSharing() bool {
	return a.gatewayIntent.Share ||
		regular(a.backend.share) && (!a.gatewayIntent.Running && a.canStartGateway() || a.gatewayIntent.Running && a.child != nil && a.child.native != nil)
}

func (a *application) toggleSharing() {
	if !a.canToggleSharing() {
		return
	}
	next := a.gatewayIntent
	next.Share = !next.Share
	// Turning sharing off on an owned gateway stops the shared child first.
	// A switch change with no child never starts a gateway.
	port := ""
	if next.Running && a.child != nil {
		port = gatewayPort
	}
	a.changeGatewayIntent(next, port)
}

func (a *application) changeGatewayIntent(next gatewayIntent, startPort string) {
	child, previous := a.child, a.gatewayIntent
	if !a.modelActionsAvailable() {
		return
	}
	if child != nil || !next.Running || !next.Share {
		a.wake.listener.Store(nil)
		a.wake.change(a.wake.mode())
	}
	a.work("正在应用网关设置…", func() (string, error) {
		dir := a.backend.stateDir()
		saveErr := next.save(dir)
		effective := previous
		switch {
		case saveErr == nil:
			effective = next
		case previous.Running && !next.Running || previous.Share && !next.Share:
			// If replacement fails, try to discard the stale opt-in. If
			// storage also refuses deletion, report that the change was not saved.
			err := os.Remove(filepath.Join(dir, gatewayIntentFile))
			if err == nil || errors.Is(err, os.ErrNotExist) {
				effective = gatewayIntent{}
				saveErr = errors.New("无法保存新网关设置，已清除旧设置；重启时网关和远程共享均关闭")
			}
		}
		var stopErr error
		// A failed opt-in must leave the owned local gateway running.
		if saveErr != nil && next.Running && next.Share {
			if child != nil && child.local != nil && previous.Running && previous.Share {
				a.queue(func() {
					if !a.closing && a.child == child {
						a.wake.listener.Store(child.local.native)
					}
				})
			}
			return "", saveErr
		}
		if child != nil {
			stopErr = child.stop()
		}
		a.queue(func() {
			a.gatewayIntent = effective
			if child != nil {
				select {
				case <-child.done:
					a.child, a.gateway = nil, gatewayPhases("unavailable", "unavailable")
				default:
					// Keep ownership so a failed stop can be retried.
				}
			}
			a.renderStatus()
		})
		if saveErr != nil {
			return "", saveErr
		}
		if stopErr != nil {
			return "", errors.New("无法确认网关已正常停止；已保存新设置，请检查网关状态")
		}
		if startPort == "" {
			return "已保存网关设置", nil
		}
		var started *gatewayChild
		var err error
		if next == previous && next.Running && next.Share && child != nil {
			started, err = a.backend.startGatewayMode(startPort, true, true)
		} else {
			started, err = next.restore(a.backend, startPort)
		}
		a.queue(func() { a.applyGatewayStart(started) })
		return "已请求启动网关", err
	})
}
