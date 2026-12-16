package main

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"unsafe"
)

var (
	user   = syscall.NewLazyDLL("user32.dll")
	kernel = syscall.NewLazyDLL("kernel32.dll")
	gdi    = syscall.NewLazyDLL("gdi32.dll")
	shell  = syscall.NewLazyDLL("shell32.dll")
	dlg    = syscall.NewLazyDLL("comdlg32.dll")
	dwm    = syscall.NewLazyDLL("dwmapi.dll")

	send         = user.NewProc("SendMessageW")
	post         = user.NewProc("PostMessageW")
	show         = user.NewProc("ShowWindow")
	enable       = user.NewProc("EnableWindow")
	setText      = user.NewProc("SetWindowTextW")
	createWindow = user.NewProc("CreateWindowExW")

	defWindowProc       = user.NewProc("DefWindowProcW")
	registerWindowClass = user.NewProc("RegisterClassExW")
	setWindowTimer      = user.NewProc("SetTimer")
	killWindowTimer     = user.NewProc("KillTimer")
	beginPaint          = user.NewProc("BeginPaint")
	endPaint            = user.NewProc("EndPaint")
	copyMemory          = kernel.NewProc("RtlMoveMemory")
	getWindowRect       = user.NewProc("GetWindowRect")
	setWindowPos        = user.NewProc("SetWindowPos")
	isDialogMessage     = user.NewProc("IsDialogMessageW")
	translateMessage    = user.NewProc("TranslateMessage")
	dispatchMessage     = user.NewProc("DispatchMessageW")
	getClientRect       = user.NewProc("GetClientRect")
	fillRect            = user.NewProc("FillRect")
	getDlgCtrlID        = user.NewProc("GetDlgCtrlID")
	drawText            = user.NewProc("DrawTextW")

	createSolidBrush = gdi.NewProc("CreateSolidBrush")
	createPen        = gdi.NewProc("CreatePen")
	selectObject     = gdi.NewProc("SelectObject")
	deleteObject     = gdi.NewProc("DeleteObject")
	setBkMode        = gdi.NewProc("SetBkMode")
	setTextColor     = gdi.NewProc("SetTextColor")
	setBkColor       = gdi.NewProc("SetBkColor")
	roundRect        = gdi.NewProc("RoundRect")
	polyline         = gdi.NewProc("Polyline")
	saveDC           = gdi.NewProc("SaveDC")
	restoreDC        = gdi.NewProc("RestoreDC")
)

func utf16(s string) *uint16 {
	return syscall.StringToUTF16Ptr(s)
}

func pointer[T any](p *T) uintptr { return uintptr(unsafe.Pointer(p)) }

func str(s string) uintptr { return pointer(utf16(s)) }

func rgb(r, g, b uint32) uintptr { return uintptr(r | g<<8 | b<<16) }

type point struct{ X, Y int32 }
type rect struct{ Left, Top, Right, Bottom int32 }

type message struct {
	hwnd           uintptr
	code           uint32
	wparam, lparam uintptr
	time           uint32
	pt             point
	private        uint32
}

type windowClass struct {
	size, style                   uint32
	procedure                     uintptr
	classExtra, windowExtra       int32
	instance, icon, cursor, brush uintptr
	menu, name                    *uint16
	smallIcon                     uintptr
}

type drawItem struct {
	controlType, controlID, itemID, action, state uint32
	hwnd, dc                                      uintptr
	area                                          rect
	data                                          uintptr
}

type openFilename struct {
	size                         uint32
	owner, instance              uintptr
	filter, custom               *uint16
	maxCustom, filterIndex       uint32
	file                         *uint16
	maxFile                      uint32
	fileTitle                    *uint16
	maxFileTitle                 uint32
	initialDir, title            *uint16
	flags                        uint32
	fileOffset, extension        uint16
	defaultExt                   *uint16
	customData, hook, template   uintptr
	reserved                     uintptr
	reservedFlags, extendedFlags uint32
}

func pickJSON(hwnd uintptr) (string, error) {
	return pickFile(hwnd, "选择外部模型配置", "*.json")
}

func pickFile(hwnd uintptr, title, pattern string) (string, error) {
	var file [32768]uint16
	filter := append(syscall.StringToUTF16(title), syscall.StringToUTF16(pattern)...)
	filter = append(filter, 0)
	args := openFilename{owner: hwnd, file: &file[0], maxFile: uint32(len(file)),
		filter: &filter[0], filterIndex: 1,
		title: utf16(title), flags: 0x00001000 | 0x00000800 | 0x00000008 | 0x00080000}
	args.size = uint32(unsafe.Sizeof(args))
	if value, _, _ := dlg.NewProc("GetOpenFileNameW").Call(pointer(&args)); value == 0 {
		code, _, _ := dlg.NewProc("CommDlgExtendedError").Call()
		if code != 0 {
			return "", fmt.Errorf("打开文件选择器失败（0x%x）", code)
		}
		return "", nil
	}
	return syscall.UTF16ToString(file[:]), nil
}

func alert(hwnd uintptr, text string, flags uintptr) uintptr {
	result, _, _ := user.NewProc("MessageBoxW").Call(hwnd, str(text), str(title), flags)
	return result
}

func copyText(hwnd uintptr, value string) error {
	if value == "" {
		return fmt.Errorf("当前没有可复制的内容")
	}
	text, err := syscall.UTF16FromString(value)
	if err != nil {
		return err
	}
	if ok, _, err := user.NewProc("OpenClipboard").Call(hwnd); ok == 0 {
		return err
	}
	defer user.NewProc("CloseClipboard").Call()
	handle, _, err := kernel.NewProc("GlobalAlloc").Call(2, uintptr(len(text)*2))
	if handle == 0 {
		return err
	}
	owned := true
	defer func() {
		if owned {
			kernel.NewProc("GlobalFree").Call(handle)
		}
	}()
	addr, _, err := kernel.NewProc("GlobalLock").Call(handle)
	if addr == 0 {
		return err
	}
	kernel.NewProc("RtlMoveMemory").Call(addr, pointer(&text[0]), uintptr(len(text)*2))
	kernel.NewProc("GlobalUnlock").Call(handle)
	if ok, _, err := user.NewProc("EmptyClipboard").Call(); ok == 0 {
		return err
	}
	if ok, _, err := user.NewProc("SetClipboardData").Call(13, handle); ok == 0 {
		return err
	}
	owned = false
	return nil
}

func openURL(hwnd uintptr, url string) error {
	result, _, _ := shell.NewProc("ShellExecuteW").Call(hwnd, str("open"), str(url), 0, 0, 1)
	if result <= 32 {
		return fmt.Errorf("无法打开默认浏览器")
	}
	return nil
}

func moveFile(source, target string, flags uintptr) error {
	if ok, _, err := kernel.NewProc("MoveFileExW").Call(str(source), str(target), flags); ok == 0 {
		return err
	}
	return nil
}

func publishDirectory(source, target string) error { return moveFile(source, target, 8) }

func atomicWrite(path string, value []byte) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".preview-write-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if _, err := file.Write(value); err != nil {
		file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return moveFile(file.Name(), path, 1|8)
}

type trayData struct {
	size                uint32
	hwnd                uintptr
	id, flags, callback uint32
	icon                uintptr
	tip                 [128]uint16
	state, stateMask    uint32
	info                [256]uint16
	version             uint32
	infoTitle           [64]uint16
	infoFlags           uint32
	guid                [16]byte
	balloonIcon         uintptr
}
