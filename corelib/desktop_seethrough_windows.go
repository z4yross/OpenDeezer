//go:build webapp && desktop && windows

package main

import (
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezerlogin"
)

// seeThroughBuild is the first Windows build that takes a system backdrop
// (DWMWA_SYSTEMBACKDROP_TYPE), "none" included: Windows 11 22H2. Before it,
// Wails gives a translucent window a blur behind it (ACCENT_ENABLE_BLURBEHIND)
// for as long as the window lives, whether the UI's transparent mode is on or
// not, which costs GPU work on every frame and makes dragging the window lag.
const seeThroughBuild = 22621

// seeThroughSupported says whether the window can be made able to show
// through cleanly on this Windows build.
func seeThroughSupported() bool {
	return windows.RtlGetVersion().BuildNumber >= seeThroughBuild
}

const (
	dwmwaSystemBackdropType = 38 // DWMWA_SYSTEMBACKDROP_TYPE
	dwmsbtNone              = 1  // DWMSBT_NONE: nothing behind the window's content
	dwmsbtMainWindow        = 2  // DWMSBT_MAINWINDOW: Mica
)

var procDwmSetWindowAttribute = windows.NewLazySystemDLL("dwmapi.dll").NewProc("DwmSetWindowAttribute")

// setSystemBackdrop puts Mica behind the window's content, or nothing when
// clear is true. It changes at any time, unlike the window's translucency.
func setSystemBackdrop(clear bool) {
	hwnd := deezerlogin.MainWindow()
	if hwnd == 0 {
		return
	}
	value := int32(dwmsbtMainWindow)
	if clear {
		value = dwmsbtNone
	}
	procDwmSetWindowAttribute.Call(hwnd, dwmwaSystemBackdropType, uintptr(unsafe.Pointer(&value)), unsafe.Sizeof(value))
}
