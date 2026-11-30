//go:build windows

package main

// Ikon tray ikut di dalam exe, lalu ditulis ke folder data karena LoadImage
// memuat ikon dari file. (Ikon digambar oleh windows/icons/gen.go.)

import (
	"bytes"
	_ "embed"
	"os"
	"path/filepath"
	"unsafe"
)

//go:embed windows/kcgdesk.ico
var iconApp []byte

//go:embed windows/kcgdesk-active.ico
var iconActive []byte

const lrLoadFromFile = 0x0010

// iconFiles menyiapkan file ikon biasa dan ikon "sedang di-remote".
func iconFiles(dir string) [2]string {
	paths := [2]string{filepath.Join(dir, "kcgdesk.ico"), filepath.Join(dir, "kcgdesk-active.ico")}
	for i, data := range [][]byte{iconApp, iconActive} {
		if old, err := os.ReadFile(paths[i]); err != nil || !bytes.Equal(old, data) {
			_ = os.WriteFile(paths[i], data, 0o644)
		}
	}
	return paths
}

// loadIconFile memuat ikon berukuran ikon kecil (tray) dari file .ico.
func loadIconFile(path string) uintptr {
	cx, _, _ := procGetSystemMetrics.Call(smCxSmIcon)
	cy, _, _ := procGetSystemMetrics.Call(smCySmIcon)
	h, _, _ := procLoadImageW.Call(0, uintptr(unsafe.Pointer(utf16Ptr(path))), imageIcon, cx, cy, lrLoadFromFile)
	return h
}

// setDPIAware: ukuran layar dan menu dalam piksel fisik (tajam di skala
// 125%/150%), dan koordinat mouse cocok dengan video. Harus sebelum ada jendela.
func setDPIAware() {
	if procSetProcessDpiAwarenessContext.Find() == nil {
		const perMonitorAwareV2 = ^uintptr(3) // DPI_AWARENESS_CONTEXT -4
		if r, _, _ := procSetProcessDpiAwarenessContext.Call(perMonitorAwareV2); r != 0 {
			return
		}
	}
	if procSetProcessDPIAware.Find() == nil {
		procSetProcessDPIAware.Call()
	}
}
