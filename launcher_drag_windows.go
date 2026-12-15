package main

import "time"

const (
	wmMouseActivate  = 0x0021
	wmNCLButtonDown  = 0x00a1
	wmNCLButtonUp    = 0x00a2
	wmMouseMove      = 0x0200
	wmLButtonUp      = 0x0202
	htCaption        = 2
	captionMoveFlags = 0x0615 // NOSIZE | NOZORDER | NOACTIVATE | NOOWNERZORDER | NOSENDCHANGING
)

type captionDragEnd uint8

const (
	captionReleased captionDragEnd = iota + 1
	captionCancelled
	captionAbandoned
)

type captionDrag struct {
	press, origin, last, threshold point
	size                           point
	nextMove                       time.Time
	period                         time.Duration
	captured, moving, timer        bool
	placing, ending                bool
	pendingEnd                     captionDragEnd
}

var (
	getCursorPos        = user.NewProc("GetCursorPos")
	getMessageExtraInfo = user.NewProc("GetMessageExtraInfo")
	getSystemMetrics    = user.NewProc("GetSystemMetrics")
	setCapture          = user.NewProc("SetCapture")
	getCapture          = user.NewProc("GetCapture")
	releaseCapture      = user.NewProc("ReleaseCapture")
	isZoomed            = user.NewProc("IsZoomed")
	setForegroundWindow = user.NewProc("SetForegroundWindow")
	monitorFromPoint    = user.NewProc("MonitorFromPoint")
	captionCursor       = func() (p point, ok bool) {
		result, _, _ := getCursorPos.Call(pointer(&p))
		return p, result != 0
	}
)

func captionMonitor(cursor point) uintptr {
	// MonitorFromPoint takes a POINT by value (one 64-bit argument on x64).
	packed := uint64(uint32(cursor.X)) | uint64(uint32(cursor.Y))<<32
	monitor, _, _ := monitorFromPoint.Call(uintptr(packed), 0) // MONITOR_DEFAULTTONULL
	return monitor
}

var captionScreen = func(cursor point) (screenInfo, bool) {
	return monitorScreen(captionMonitor(cursor))
}

func captionDock(target, cursor, size point, info screenInfo, margin int32) point {
	work, screen := info.work, info.screen
	if size.X > work.Right-work.Left || size.Y > work.Bottom-work.Top {
		return target
	}
	// A taskbar can inset the work area. Accept either its inner edge or
	// the monitor edge, but always dock the window inside the work area.
	near := func(coordinate, monitorEdge, workEdge int32) bool {
		return (coordinate >= monitorEdge-margin && coordinate <= monitorEdge+margin) ||
			(coordinate >= workEdge-margin && coordinate <= workEdge+margin)
	}
	left := near(cursor.X, screen.Left, work.Left)
	right := near(cursor.X, screen.Right-1, work.Right-1)
	top := near(cursor.Y, screen.Top, work.Top)
	bottom := near(cursor.Y, screen.Bottom-1, work.Bottom-1)
	if !left && !right && !top {
		return target // No bottom-edge-only dock.
	}

	target.X = min(max(target.X, work.Left), work.Right-size.X)
	target.Y = min(max(target.Y, work.Top), work.Bottom-size.Y)
	switch {
	case left:
		target.X = work.Left
	case right:
		target.X = work.Right - size.X
	}
	switch {
	case top:
		target.Y = work.Top
	case bottom:
		target.Y = work.Bottom - size.Y
	}
	return target
}

func (a *application) beginCaptionDrag(press point) bool {
	if a.closing || a.captionDrag.captured || a.inSizeMove {
		return false
	}
	// Mouse messages promoted from pen or touch keep their native path.
	if extra, _, _ := getMessageExtraInfo.Call(); extra&0xffffff00 == 0xff515700 {
		return false
	}
	if zoomed, _, _ := isZoomed.Call(a.hwnd); zoomed != 0 {
		return false
	}
	if captured, _, _ := getCapture.Call(); captured != 0 {
		return false
	}
	// We consume the press before DefWindowProc can raise the caption.
	// Do this just once on the real press, before taking mouse capture.
	if foreground, _, _ := getForegroundWindow.Call(); foreground != a.hwnd {
		setForegroundWindow.Call(a.hwnd)
	}
	var bounds rect
	if ok, _, _ := getWindowRect.Call(a.hwnd, pointer(&bounds)); ok == 0 {
		return false
	}
	dx, _, _ := getSystemMetrics.Call(68) // SM_CXDRAG
	dy, _, _ := getSystemMetrics.Call(69) // SM_CYDRAG
	setCapture.Call(a.hwnd)
	if captured, _, _ := getCapture.Call(); captured != a.hwnd {
		return false
	}
	// MSG.pt is the full signed screen point of the press. Only the press
	// supplies an anchor; subsequent message coordinates can be far behind.
	origin := point{bounds.Left, bounds.Top}
	a.captionDrag = captionDrag{captured: true, press: press, origin: origin, last: origin,
		period:    a.dragRate.period(press),
		size:      point{bounds.Right - bounds.Left, bounds.Bottom - bounds.Top},
		threshold: point{max(1, int32(dx)), max(1, int32(dy))}}
	return true
}

func (a *application) stopCaptionTimer() {
	if a.captionDrag.timer {
		a.captionDrag.timer = false
		killWindowTimer.Call(a.hwnd, timerCaptionDrag)
	}
}

func (a *application) updateCaptionDrag(final bool) {
	d := &a.captionDrag
	if d.placing || (d.ending && !final) {
		return
	}
	if captured, _, _ := getCapture.Call(); captured != a.hwnd {
		a.endCaptionDrag(captionCancelled)
		return
	}
	cursor, ok := captionCursor()
	if !ok {
		return
	}
	dx, dy := cursor.X-d.press.X, cursor.Y-d.press.Y
	if !d.moving {
		if dx >= -d.threshold.X && dx <= d.threshold.X && dy >= -d.threshold.Y && dy <= d.threshold.Y {
			return
		}
		d.moving = true
		a.suspendMoveUI()
	}
	target := point{d.origin.X + dx, d.origin.Y + dy}
	if final {
		if info, ok := captionScreen(cursor); ok {
			target = captionDock(target, cursor, d.size, info, int32(a.px(12)))
		}
	}
	if target == d.last {
		a.stopCaptionTimer()
		return
	}
	now := time.Now()
	if !final && now.Before(d.nextMove) {
		// The timer only flushes the tail if input goes quiet. Rising input
		// pressure cannot starve placement: each move also checks the deadline.
		if !d.timer {
			delay := (min(d.period, d.nextMove.Sub(now)) + time.Millisecond - 1) / time.Millisecond
			timer, _, _ := setWindowTimer.Call(a.hwnd, timerCaptionDrag, uintptr(delay), 0)
			d.timer = timer != 0
		}
		return
	}
	a.stopCaptionTimer()
	d.nextMove = now.Add(d.period)
	a.placeCaptionDrag(target)
	if d.pendingEnd != 0 && !d.ending {
		a.endCaptionDrag(d.pendingEnd)
	}
}

func (a *application) placeCaptionDrag(target point) {
	d := &a.captionDrag
	d.placing = true
	if ok, _, _ := setWindowPos.Call(a.hwnd, 0, uintptr(target.X), uintptr(target.Y), 0, 0, captionMoveFlags); ok != 0 {
		d.last = target
	}
	d.placing = false
}

func (a *application) endCaptionDrag(end captionDragEnd) {
	d := &a.captionDrag
	if !d.captured {
		return
	}
	// SetWindowPos can send window messages synchronously. Finish after
	// it unwinds, with cancellation taking precedence over release.
	if d.placing || d.ending {
		d.pendingEnd = max(d.pendingEnd, end)
		return
	}
	d.ending = true
	if end == captionReleased {
		a.updateCaptionDrag(true)
		end = max(end, d.pendingEnd)
	}
	a.stopCaptionTimer()
	if end == captionCancelled && d.last != d.origin {
		a.placeCaptionDrag(d.origin)
	}
	moving := d.moving
	*d = captionDrag{} // ReleaseCapture sends WM_CAPTURECHANGED synchronously.
	if captured, _, _ := getCapture.Call(); captured == a.hwnd {
		releaseCapture.Call()
	}
	if moving {
		a.resumeMoveUI()
	}
}
