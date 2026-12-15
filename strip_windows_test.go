package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"testing"
	"time"
	"unsafe"

	"github.com/coder/websocket"
)

func TestStripRollingOutput(t *testing.T) {
	var sampler tokenSampler
	var m monitorState
	start := time.Now()
	step := func(sec int, id string, count int64, busy bool) {
		snap := tokenSnapshot{at: start.Add(time.Duration(sec) * time.Second), busy: busy}
		if id != "" {
			snap.turns = []liveTurn{{id: id, started: 1, tokens: count}}
		}
		round, live, mean := sampler.update(snap)
		m.sample = resourceSample{tokenAt: sampler.at, round: round, live: live, mean: mean, output: sampler.output}
		m.text.observe(m.sample)
	}
	check := func(seconds int, wantLo, wantHi reading) {
		t.Helper()
		lo, hi := m.text.extrema(seconds)
		if lo != wantLo || hi != wantHi {
			t.Fatal(seconds, lo, hi)
		}
	}
	step(0, "", 0, true)
	step(2, "a", 0, true)
	if m.sample.live != measured(0) {
		t.Fatal("pending rate is missing")
	}
	step(4, "a", 1, true)
	check(10, reading{}, reading{})
	if m.sample.live.valid || len(m.text.points) != 0 {
		t.Fatal("one token without timing was treated as a rate")
	}
	step(6, "a", 101, true)
	step(8, "a", 121, true)
	step(10, "a", 161, true)
	step(12, "a", 221, true)
	check(5, measured(10), measured(30))
	check(10, measured(10), measured(50))
	step(14, "a", 221, true)
	step(16, "a", 261, true)
	check(5, measured(20), measured(30))
	if p := m.text.points; len(p) != 5 || !p[0].start || p[1].start || !p[4].start {
		t.Fatal("gap", p)
	}
	step(40, "", 0, false)
	check(10, measured(10), measured(50))
	if m.sample.live.valid || !m.sample.mean.valid || m.cells(defaultMonitor(), reading{}, sampler.at)[0].number != "--" {
		t.Fatal("idle", m.sample)
	}
	step(42, "", 0, true)
	check(10, reading{}, reading{})
	if m.sample.mean.valid || m.cells(defaultMonitor(), reading{}, sampler.at)[0].number != "0" {
		t.Fatal("pre-first", m.sample)
	}
	step(44, "b", 20, true)
	step(46, "b", 26, true)
	check(10, measured(3), measured(3))
	if !m.text.points[5].start {
		t.Fatal("joined different rounds")
	}
	step(48, "c", 1, true)
	check(10, reading{}, reading{})
}

func TestStripSharedTimeIndependentScales(t *testing.T) {
	now := time.Now()
	for _, peak := range []float64{500, 2} {
		points := []ratePoint{{now.Add(-11 * time.Second), peak * 10, true}, {now.Add(-8 * time.Second), peak, false}, {now.Add(-5 * time.Second), peak / 2, false}, {now.Add(-time.Second), peak, true}}
		var got []point
		projectTrace(rect{0, 4, 101, 25}, points, now, 10, func(x, y int32, start bool) {
			if start != (len(got) != 1) {
				t.Fatal("incorrect line break", x)
			}
			got = append(got, point{x, y})
		})
		if len(got) != 3 || got[0] != (point{20, 4}) || got[1] != (point{50, 14}) || got[2] != (point{90, 4}) {
			t.Fatal(got)
		}
		projectTrace(rect{0, 4, 101, 25}, points, now.Add(time.Minute), 60, func(int32, int32, bool) { t.Fatal("expired sample") })
	}
}

func TestSamplerProgressDeltas(t *testing.T) {
	var trace samplingTrace
	w := progressWatch{trace: &trace, graph: map[string]imageNode{"5": {ClassType: "KSampler"}, "6": {ClassType: "VAEDecode"}}}
	now := time.Now()
	event := func(id, node string, n, ms int) {
		e := progressEvent{Type: "progress", at: now.Add(time.Duration(ms) * time.Millisecond)}
		e.Data.Prompt, e.Data.Node, e.Data.Value, e.Data.Max = id, node, n, 25
		w.apply(e)
	}
	event("p", "5", 1, 0)
	event("other", "5", 6, 100)
	w.bind("p")
	event("p", "6", 9, 200)
	event("p", "5", 1, 300)
	event("p", "5", 3, 500)
	event("p", "5", 4, 1000)
	if pts, v := trace.snapshot(now.Add(time.Second)); len(pts) != 2 || pts[0].value != 4 || v != measured(2) || pts[1].start {
		t.Fatal(pts, v)
	}
	if _, v := trace.snapshot(now.Add(6 * time.Second)); v.valid {
		t.Fatal("stale rate")
	}
	event("p", "5", 5, 6100)
	event("p", "5", 6, 6600)
	event("p", "5", 1, 6800)
	event("p", "5", 2, 7000)
	if pts, v := trace.snapshot(now.Add(7 * time.Second)); len(pts) != 4 || !pts[2].start || !pts[3].start || v != measured(5) {
		t.Fatal(pts, v)
	}
}

func TestComfyLoopbackProgress(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	connected := make(chan *websocket.Conn, 1)
	server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/ws" || r.URL.Query().Get("clientId") != "job-1" || r.Header.Get("Authorization") != "" {
			t.Error("bad subscription")
			return
		}
		conn, err := websocket.Accept(rw, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		connected <- conn
		<-conn.CloseRead(ctx).Done()
	}))
	defer server.Close()
	var trace samplingTrace
	w := trace.watch(ctx, newComfyClient(server.Listener.Addr().(*net.TCPAddr).Port), "job-1", map[string]imageNode{"5": {ClassType: "KSampler"}})
	defer w.close()
	if w.cancel == nil {
		t.Fatal("dial failed")
	}
	conn := <-connected
	write := func(kind websocket.MessageType, data string) {
		t.Helper()
		if err := conn.Write(ctx, kind, []byte(data)); err != nil {
			t.Fatal(err)
		}
		if err := conn.Ping(ctx); err != nil {
			t.Fatal(err)
		}
	}
	const msg = `{"type":"progress","data":{"prompt_id":"p","node":"5","value":%d,"max":10}}`
	write(websocket.MessageText, fmt.Sprintf(msg, 1))
	w.bind("p")
	write(websocket.MessageBinary, fmt.Sprintf(msg, 8))
	time.Sleep(25 * time.Millisecond) // separate step receipts even on coarse clocks
	write(websocket.MessageText, fmt.Sprintf(msg, 3))
	if pts, v := trace.snapshot(time.Now()); len(pts) != 1 || !v.valid || v.value <= 0 {
		w.close()
		t.Fatal(pts, v, w.previous)
	}
	write(websocket.MessageText, `{"type":"executing","data":{"prompt_id":"p","node":null}}`)
	if _, v := trace.snapshot(time.Now()); v.valid {
		t.Fatal("continued through idle")
	}
	w.close()
}

func testStripControls(t *testing.T, a *application) {
	t.Helper()
	if a.page != stripPage {
		t.Fatal("settings page")
	}
	want := a.monitor.config()
	if want.GraphSeconds != 30 || want.RangeSeconds != 10 {
		t.Fatal(want)
	}
	for _, change := range [][2]int{{1, 2}, {3, 0}, {2, 2}, {1, 0}, {2, 0}, {3, 1}, {0, 4}, {4, 2}, {5, 0}} {
		i, j := change[0], change[1]
		id := stripChoice + i
		h := a.controls[id].handle
		send.Call(h, 0x14e, uintptr(j), 0)
		send.Call(a.hwnd, 0x111, uintptr(1<<16|id), h)
		*want.stripFields()[i] = stripOptions[i].values[j]
		var saved monitorState
		saved.load(a.backend.stateDir())
		if saved.config() != want || a.monitor.config() != want {
			t.Fatal("settings coupled", change, saved.config(), want)
		}
	}
	for id := 490; id <= 499; id++ {
		h := a.controls[id].handle
		font, _, _ := send.Call(h, 0x31, 0, 0)
		assertResourceTextFits(t, h, font, controlValue(h))
	}
	h := a.controls[overlayGameToggle].handle
	assertResourceTextFits(t, h, a.font, controlValue(h))
}

func TestStripCompactGDI(t *testing.T) {
	// A compatible DC created without a source DC is owned by the calling
	// Win32 thread. Keep selection, text measurement and GdiFlush on that thread.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	for _, tc := range []struct {
		value float64
		want  string
	}{{0, "0"}, {0.001, "<0.1"}, {99.94, "99.9"}, {99.95, "100"},
		{999.49, "999"}, {999.5, "1.0k"}, {13500, "14k"}, {999500, "1.0M"}} {
		if got := stripNumber(measured(tc.value), false); got != tc.want {
			t.Fatalf("%g: got %q, want %q", tc.value, got, tc.want)
		}
	}
	dc, _, _ := gdi.NewProc("CreateCompatibleDC").Call(0)
	if dc == 0 {
		t.Fatal("CreateCompatibleDC")
	}
	defer gdi.NewProc("DeleteDC").Call(dc)
	now := time.Now()
	typical := monitorState{sample: resourceSample{live: measured(128), mean: measured(32), temperature: measured(78),
		cpu: measured(24), gpu: measured(98), ram: measured(1), ramTotal: 2, vram: measured(9), vramTotal: 10,
		read: measured(13500), write: measured(6400)}}
	typical.text.rates = []ratePoint{{now.Add(-time.Second), 12, true}, {now, 128, false}}
	for _, dpi := range []int{96, 120, 144} {
		px := (&application{dpi: dpi}).px
		for detail := 0; detail <= 4; detail++ {
			for _, font := range []int{12, 14, 18} {
				for _, graph := range []int{80, 140, 220} {
					c := defaultMonitor()
					c.Detail, c.FontSize, c.GraphWidth = detail, font, graph
					cells := typical.cells(c, measured(2.4), now)
					wide := layoutStrip(dc, dpi, c, 2560, cells)
					if len(wide.placements) != []int{1, 5, 6, 8, 13}[detail] {
						t.Fatal("missing fields", dpi, c, wide)
					}
					narrow := layoutStrip(dc, dpi, c, 640-int32(2*px(10)), cells)
					if len(narrow.placements) == 0 || narrow.size.X > 640-int32(2*px(10)) {
						t.Fatal("narrow display", dpi, c, narrow)
					}
					gdi.NewProc("DeleteObject").Call(narrow.font)
					idle := (&monitorState{}).cells(c, reading{}, now)
					stress := append([]stripCell(nil), cells...)
					for i := range stress {
						switch stress[i].unit {
						case "%", "°C":
							stress[i].number = "100"
						default:
							if stress[i].number != "" {
								stress[i].number = stripNumber(measured(888e30), false)
							}
						}
					}
					for sample, readings := range [][]stripCell{cells, idle, stress} {
						got := layoutStrip(dc, dpi, c, 2560, readings)
						if got.size != wide.size || len(got.placements) != len(cells) {
							t.Fatalf("HUD size changed at %d DPI, sample %d, config %+v: got %v (%d fields), want %v (%d fields)",
								dpi, sample, c, got.size, len(got.placements), wide.size, len(cells))
						}
						old, _, _ := gdi.NewProc("SelectObject").Call(dc, got.font)
						var right int32
						for i, p := range got.placements {
							cell := readings[i]
							if p.box != wide.placements[i].box || p.box.Left <= right || p.box.Right >= got.size.X {
								t.Fatal("unstable or overlapping cells", dpi, c, p)
							}
							if cell.number == "" {
								if p.box.Right-p.box.Left != int32(px(graph)) {
									t.Fatal("graph width changed with font", dpi, c, p.box)
								}
							} else if p.label+stripExtent(dc, cell.label).X > p.number ||
								p.number+stripExtent(dc, cell.number).X > p.unit || p.unit+stripExtent(dc, cell.unit).X > p.box.Right {
								t.Fatal("text runs overlap", dpi, c, cell, p)
							}
							right = p.box.Right
						}
						gdi.NewProc("SelectObject").Call(dc, old)
						gdi.NewProc("DeleteObject").Call(got.font)
					}
					if font == 14 && graph == 140 {
						oldWidth := []int{120, 398, 398, 560, 1000}[detail]
						if detail >= 2 {
							oldWidth += graph
						}
						t.Logf("%d DPI detail %d, old %dx%d -> new %dx%d px", dpi, detail, px(oldWidth), px(26), wide.size.X, wide.size.Y)
						if wide.size.X >= int32(px(oldWidth)) || wide.size.Y >= int32(px(26)) {
							t.Fatal("HUD did not get more compact")
						}
						testStripPixels(t, dc, wide, cells, now, typical.text.rates)
					}
					screen := rect{-2560, -200, 0, 1240}
					margin := int32(px(10))
					b := overlayBounds(screen, margin, 0, wide.size)
					if b.Left-screen.Left > screen.Right-b.Right || screen.Right-b.Right-(b.Left-screen.Left) > 1 ||
						b.Bottom != screen.Bottom || b.Top < screen.Top {
						t.Fatal("bottom placement", dpi, b, screen)
					}
					gdi.NewProc("DeleteObject").Call(wide.font)
				}
			}
		}
	}
}

func testStripPixels(t *testing.T, dc uintptr, layout stripLayout, cells []stripCell, now time.Time, green []ratePoint) {
	t.Helper()
	// A guard pixel on each trailing edge catches ink outside the actual DIB
	// dimensions instead of letting GDI silently clip it at the bitmap edge.
	w, h := layout.size.X+1, layout.size.Y+1
	header := [11]int32{40, w, -h, 32<<16 | 1}
	var pixels *uint32
	bmp, _, _ := gdi.NewProc("CreateDIBSection").Call(dc, uintptr(unsafe.Pointer(&header)), 0, uintptr(unsafe.Pointer(&pixels)), 0, 0)
	if bmp == 0 {
		t.Fatal("CreateDIBSection")
	}
	defer gdi.NewProc("DeleteObject").Call(bmp)
	old, _, _ := gdi.NewProc("SelectObject").Call(dc, bmp)
	defer gdi.NewProc("SelectObject").Call(dc, old)
	data := unsafe.Slice(pixels, int(w*h))
	clear(data)
	red := []ratePoint{{now.Add(-5 * time.Second), 2, true}, {now.Add(-2 * time.Second), 1, false}}
	paintStrip(dc, layout, cells, green, red, now, 30)
	gdi.NewProc("GdiFlush").Call()
	for i, p := range layout.placements {
		var ink int
		for y := p.box.Top; y < p.box.Bottom; y++ {
			for x := p.box.Left; x < p.box.Right; x++ {
				if data[y*w+x] != 0 {
					ink++
				}
			}
		}
		if ink == 0 {
			t.Fatal("cell did not paint", cells[i], p)
		}
	}
	for y := int32(0); y < h; y++ {
		for x := int32(0); x < w; x++ {
			if (x == 0 || x == w-1 || y == 0 || y == h-1) && data[y*w+x] != 0 {
				t.Fatal("ink on bitmap edge/guard pixel", x, y, w, h)
			}
		}
	}
}
