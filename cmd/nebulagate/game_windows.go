package main

import (
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Require a specific game executable in a game installation, sustained
// foreground focus, and then track that process through alt-tab until exit.
func knownGame(path string) bool {
	path = strings.ToLower(filepath.Clean(path))
	if !filepath.IsAbs(path) {
		return false
	}
	switch filepath.Base(path) {
	case "cs2.exe", "dota2.exe", "noita.exe", "peak.exe":
		return strings.Contains(path, `\steamapps\common\`) || strings.HasSuffix(path, `\noita学习版\noita.exe`)
	case "league of legends.exe", "valorant-win64-shipping.exe":
		return strings.Contains(path, `\riot games\`)
	case "genshinimpact.exe", "yuanshen.exe":
		return strings.Contains(path, `\genshin impact game\`)
	}
	return false
}

type gameWatch struct {
	cfg          gameConfig
	gpu          gpuQuery
	epoch        uint64
	last         time.Time
	name         string
	pid          uint32
	process      windows.Handle
	since, until time.Time
	active       bool
}

// Published by the detector; readers never access its PDH or process handles.
type gameDetection struct {
	since, until time.Time
	name         string
	epoch        uint64
}

func (g *gameDetection) busy(now time.Time) bool {
	return g != nil && (!g.since.IsZero() || now.Before(g.until))
}

func (m *monitorState) startGameWatch(hwnd uintptr) func() {
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		var g gameWatch
		defer g.close()
		tick := time.NewTicker(imageTick)
		defer tick.Stop()
		for {
			c := m.config()
			var next gameDetection
			busy, entered := g.sample(c.gameConfig, c.HideHUDInGame || c.Mode != gameOff)
			if busy {
				if g.active {
					next = gameDetection{since: g.since, name: g.name, epoch: g.epoch}
				} else {
					next.until = g.until
				}
			}
			if prev := m.game.Load(); prev == nil || *prev != next {
				m.game.Store(&next)
			}
			if entered != 0 {
				// Snapshot the game's monitor before the UI processes the message.
				if monitor, _, _ := user.NewProc("MonitorFromWindow").Call(entered, 2); monitor != 0 {
					post.Call(hwnd, msgGameEntry, monitor, 0)
				}
			}
			select {
			case <-stop:
				return
			case <-tick.C:
			}
		}
	}()
	return func() { close(stop); <-done }
}

func (g *gameWatch) close() {
	g.gpu.close()
	if g.process != 0 {
		windows.CloseHandle(g.process)
	}
	*g = gameWatch{}
}

func listed(list, name string) bool {
	for _, entry := range strings.FieldsFunc(list, func(r rune) bool { return strings.ContainsRune(";,，；\n", r) }) {
		if strings.EqualFold(strings.TrimSpace(entry), name) {
			return true
		}
	}
	return false
}
func (c gameConfig) identity(path string) (explicit, blocked bool) {
	name := strings.ToLower(filepath.Base(path))
	if listed(c.Exclude, name) {
		return false, true
	}
	if listed(c.Include, name) {
		return true, false
	}
	switch name {
	case "chrome.exe", "firefox.exe", "msedge.exe", "msedgewebview2.exe", "opera.exe", "brave.exe", "vivaldi.exe", "browser.exe", "iexplore.exe",
		"vlc.exe", "mpv.exe", "potplayermini64.exe", "potplayermini.exe", "wmplayer.exe", "mpc-hc64.exe", "mpc-be64.exe", "video.ui.exe", "obs64.exe",
		"explorer.exe", "dwm.exe", "shellexperiencehost.exe", "applicationframehost.exe", "wallpaper64.exe", "wallpaper32.exe", "steam.exe", "steamwebhelper.exe", "discord.exe",
		"python.exe", "pythonw.exe", "nebulagate.exe", "nativelauncher.exe", "strata.exe", "strata-q4-lite.exe", "basalt.exe", "llama-server.exe", "ollama.exe", "lm studio.exe", "comfyui.exe", "opencode.exe", "codex.exe":
		return false, true
	}
	return knownGame(path), false
}
func fullMonitor(h uintptr, r rect) bool {
	var b rect
	if ok, _, _ := getWindowRect.Call(h, uintptr(unsafe.Pointer(&b))); ok == 0 {
		return false
	}
	return coversScreen(b, r)
}
func coversScreen(b, r rect) bool {
	return b.Left <= r.Left+2 && b.Top <= r.Top+2 && b.Right >= r.Right-2 && b.Bottom >= r.Bottom-2
}
func foregroundFull(h uintptr) bool {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer physicalCoordinates()()
	m, ok := foregroundScreen(h)
	return ok && fullMonitor(h, m.screen)
}
func direct3D(pid uint32) bool {
	s, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPMODULE|windows.TH32CS_SNAPMODULE32, pid)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(s)
	var mod windows.ModuleEntry32
	mod.Size = uint32(unsafe.Sizeof(mod))
	for e := windows.Module32First(s, &mod); e == nil; e = windows.Module32Next(s, &mod) {
		switch strings.ToLower(windows.UTF16ToString(mod.Module[:])) {
		case "d3d9.dll", "d3d10.dll", "d3d11.dll", "d3d12.dll", "d3d12core.dll":
			return true
		}
	}
	return false
}

const lowFreeVRAMMiB = 1024

func (c gameConfig) heavy(v processGPU, freeMiB func() int) bool {
	if v.threeD.valid && v.threeD.value >= float64(c.Percent) {
		return true
	}
	if !v.dedicated.valid {
		return false
	}
	if v.dedicated.value >= float64(c.DedicatedMiB)*(1<<20) {
		return true
	}
	if v.dedicated.value >= float64(c.MiB)*(1<<20) {
		free := freeMiB()
		return free >= 0 && free < lowFreeVRAMMiB
	}
	return false
}
func (g *gameWatch) observe(now time.Time, pid uint32, match bool) bool {
	if !match {
		g.pid = 0
		g.since = time.Time{}
		return now.Before(g.until)
	}
	if pid != g.pid || now.Sub(g.last) > 3*imageTick {
		g.pid, g.since, g.epoch = pid, now, slots.epoch.Load()
	}
	g.last = now
	if now.Sub(g.since) >= time.Duration(g.cfg.Sustain)*time.Second {
		g.active = true
	}
	return g.active || now.Before(g.until)
}
func (g *gameWatch) exited(now time.Time) {
	c := g.cfg
	g.close()
	g.cfg = c
	g.until = now.Add(time.Duration(c.Cooldown) * time.Second)
}
func (g *gameWatch) configure(c gameConfig, enabled bool) {
	if !enabled || g.active && listed(c.Exclude, g.name) {
		g.close()
	}
	// Resource mode and unrelated edits don't interrupt confirmed tracking.
	// Recognition edits reset only an unconfirmed candidate.
	if c != g.cfg {
		old, next := g.cfg, c
		old.Mode, next.Mode = 0, 0
		if !g.active && old != next {
			until := g.until
			g.close()
			g.until = until
		}
		g.cfg = c
	}
}

// The window is returned only when the foreground candidate is confirmed.
func (g *gameWatch) sample(c gameConfig, enabled bool) (busy bool, entered uintptr) {
	g.configure(c, enabled)
	if !enabled {
		return false, 0
	}
	now := time.Now()
	if g.process != 0 {
		status, err := windows.WaitForSingleObject(g.process, 0)
		if err == nil && status == uint32(windows.WAIT_TIMEOUT) {
			return true, 0
		}
		g.exited(now)
	}
	var pid uint32
	h, _, _ := user.NewProc("GetForegroundWindow").Call()
	user.NewProc("GetWindowThreadProcessId").Call(h, pointer(&pid))
	p, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, pid)
	if err != nil {
		return g.observe(now, 0, false), 0
	}
	var buf [1024]uint16
	n := uint32(len(buf))
	match := false
	path := ""
	if windows.QueryFullProcessImageName(p, 0, &buf[0], &n) == nil {
		path = windows.UTF16ToString(buf[:n])
		explicit, blocked := c.identity(path)
		match = explicit
		if !explicit && !blocked && foregroundFull(h) {
			match = c.heavy(g.gpu.collect(now)[pid], actualFree) && direct3D(pid)
		} else {
			g.gpu.close()
		}
	}
	busy = g.observe(now, pid, match)
	if g.active {
		g.process = p
		g.name = filepath.Base(path)
		g.gpu.close()
		return busy, h
	}
	windows.CloseHandle(p)
	return busy, 0
}
