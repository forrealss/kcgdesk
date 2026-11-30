//go:build windows

package main

// Fungsi dan konstanta Win32 yang dipakai versi Windows.

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user32   = windows.NewLazySystemDLL("user32.dll")
	shell32  = windows.NewLazySystemDLL("shell32.dll")
	kernel32 = windows.NewLazySystemDLL("kernel32.dll")
	wtsapi32 = windows.NewLazySystemDLL("wtsapi32.dll")

	procSendInput                     = user32.NewProc("SendInput")
	procGetSystemMetrics              = user32.NewProc("GetSystemMetrics")
	procOpenInputDesktop              = user32.NewProc("OpenInputDesktop")
	procCloseDesktop                  = user32.NewProc("CloseDesktop")
	procGetUserObjectInfoW            = user32.NewProc("GetUserObjectInformationW")
	procRegisterClassExW              = user32.NewProc("RegisterClassExW")
	procCreateWindowExW               = user32.NewProc("CreateWindowExW")
	procDefWindowProcW                = user32.NewProc("DefWindowProcW")
	procDestroyWindow                 = user32.NewProc("DestroyWindow")
	procGetMessageW                   = user32.NewProc("GetMessageW")
	procTranslateMessage              = user32.NewProc("TranslateMessage")
	procDispatchMessageW              = user32.NewProc("DispatchMessageW")
	procPostMessageW                  = user32.NewProc("PostMessageW")
	procPostQuitMessage               = user32.NewProc("PostQuitMessage")
	procCreatePopupMenu               = user32.NewProc("CreatePopupMenu")
	procAppendMenuW                   = user32.NewProc("AppendMenuW")
	procSetMenuDefaultItem            = user32.NewProc("SetMenuDefaultItem")
	procTrackPopupMenu                = user32.NewProc("TrackPopupMenu")
	procDestroyMenu                   = user32.NewProc("DestroyMenu")
	procSetForegroundWindow           = user32.NewProc("SetForegroundWindow")
	procGetCursorPos                  = user32.NewProc("GetCursorPos")
	procLoadImageW                    = user32.NewProc("LoadImageW")
	procRegisterWindowMessageW        = user32.NewProc("RegisterWindowMessageW")
	procMessageBoxW                   = user32.NewProc("MessageBoxW")
	procSetProcessDpiAwarenessContext = user32.NewProc("SetProcessDpiAwarenessContext")
	procSetProcessDPIAware            = user32.NewProc("SetProcessDPIAware")
	procShellNotifyIconW              = shell32.NewProc("Shell_NotifyIconW")
	procShellExecuteW                 = shell32.NewProc("ShellExecuteW")
	procGetModuleHandleW              = kernel32.NewProc("GetModuleHandleW")
	procWTSQuerySessionInfoW          = wtsapi32.NewProc("WTSQuerySessionInformationW")
	procWTSFreeMemory                 = wtsapi32.NewProc("WTSFreeMemory")
)

const (
	// SendInput
	inputMouse           = 0
	inputKeyboard        = 1
	mouseeventfMove      = 0x0001
	mouseeventfWheel     = 0x0800
	mouseeventfHWheel    = 0x1000
	mouseeventfAbsolute  = 0x8000
	keyeventfExtendedKey = 0x0001
	keyeventfKeyUp       = 0x0002
	keyeventfUnicode     = 0x0004
	keyeventfScancode    = 0x0008

	// GetSystemMetrics
	smCxScreen = 0
	smCyScreen = 1
	smCxSmIcon = 49
	smCySmIcon = 50

	// Pesan jendela
	wmNull            = 0x0000
	wmDestroy         = 0x0002
	wmClose           = 0x0010
	wmQueryEndSession = 0x0011
	wmEndSession      = 0x0016
	wmLButtonUp       = 0x0202
	wmRButtonUp       = 0x0205
	wmUser            = 0x0400
	wmApp             = 0x8000

	// Shell_NotifyIcon
	nimAdd              = 0
	nimModify           = 1
	nimDelete           = 2
	nifMessage          = 0x01
	nifIcon             = 0x02
	nifTip              = 0x04
	nifInfo             = 0x10
	niifUser            = 0x04
	ninBalloonUserClick = wmUser + 5

	// Menu
	mfString       = 0x0000
	mfGrayed       = 0x0001
	mfChecked      = 0x0008
	mfSeparator    = 0x0800
	tpmRightButton = 0x0002
	tpmNoNotify    = 0x0080
	tpmReturnCmd   = 0x0100

	imageIcon      = 1
	lrDefaultColor = 0
	lrShared       = 0x8000
	lrDefaultSize  = 0x0040
	idiApplication = 32512

	swShowNormal = 1

	mbOK            = 0x0
	mbIconError     = 0x10
	mbIconInfo      = 0x40
	mbSetForeground = 0x10000
)

func utf16Ptr(s string) *uint16 {
	p, err := windows.UTF16PtrFromString(s)
	if err != nil {
		p, _ = windows.UTF16PtrFromString("?")
	}
	return p
}

// copyUTF16 menyalin s ke buffer WCHAR tetap (dipotong, diakhiri NUL).
func copyUTF16(dst []uint16, s string) {
	u, _ := windows.UTF16FromString(s)
	if len(u) > len(dst) {
		u = u[:len(dst)]
		u[len(u)-1] = 0
	}
	copy(dst, u)
}

func messageBox(title, text string, flags uint32) {
	procMessageBoxW.Call(0, uintptr(unsafe.Pointer(utf16Ptr(text))), uintptr(unsafe.Pointer(utf16Ptr(title))),
		uintptr(flags|mbSetForeground))
}

// shellOpen membuka alamat web (browser bawaan) atau folder (Explorer).
func shellOpen(target string) {
	procShellExecuteW.Call(0, uintptr(unsafe.Pointer(utf16Ptr("open"))), uintptr(unsafe.Pointer(utf16Ptr(target))),
		0, 0, swShowNormal)
}
