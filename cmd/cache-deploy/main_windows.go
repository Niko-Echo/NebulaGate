package main

import (
	"errors"
	"os"
	"unsafe"

	"native-launcher/internal/cacheauth"

	"golang.org/x/sys/windows"
)

func dialog(text string, flags uintptr) uintptr {
	proc := windows.NewLazySystemDLL("user32.dll").NewProc("MessageBoxW")
	result, _, _ := proc.Call(0, uintptr(unsafe.Pointer(windows.StringToUTF16Ptr(text))),
		uintptr(unsafe.Pointer(windows.StringToUTF16Ptr("NebulaGate — Cache authorization"))), flags)
	return result
}

func main() {
	if len(os.Args) != 3 || !windows.GetCurrentProcessToken().IsElevated() {
		os.Exit(2)
	}
	if os.Args[1] == "clean-once" {
		os.Exit(int(cacheauth.ServeManual(os.Args[2])))
	}
	err := cacheauth.Admin(os.Args[1], os.Args[2], helperPayload, func(summary string) bool {
		return dialog(summary, 0x4|0x30|0x100|0x10000) == 6 // Yes/No with No as default.
	})
	if errors.Is(err, windows.ERROR_CANCELLED) {
		os.Exit(int(windows.ERROR_CANCELLED))
	}
	if err != nil {
		dialog(err.Error(), 0x10|0x10000)
		os.Exit(1)
	}
}
