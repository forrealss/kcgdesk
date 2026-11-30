//go:build windows

package main

// Nyala otomatis saat login: nilai "kcgdesk" di
// HKCU\Software\Microsoft\Windows\CurrentVersion\Run (per pengguna, tanpa admin).
// Kalau dimatikan lewat Task Manager > Startup apps, Windows mencatatnya di
// ...\Explorer\StartupApproved\Run; itu juga dihormati di sini.

import (
	"errors"
	"os"

	"golang.org/x/sys/windows/registry"
)

const (
	runKeyPath      = `Software\Microsoft\Windows\CurrentVersion\Run`
	approvedKeyPath = `Software\Microsoft\Windows\CurrentVersion\Explorer\StartupApproved\Run`
	runValueName    = "kcgdesk"
)

func autostartEnabled() bool {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKeyPath, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	v, _, err := k.GetStringValue(runValueName)
	k.Close()
	if err != nil || v == "" {
		return false
	}
	if a, err := registry.OpenKey(registry.CURRENT_USER, approvedKeyPath, registry.QUERY_VALUE); err == nil {
		defer a.Close()
		if b, _, err := a.GetBinaryValue(runValueName); err == nil && len(b) > 0 && b[0]&1 == 1 {
			return false // dimatikan di Task Manager
		}
	}
	return true
}

func setAutostart(on bool) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, runKeyPath, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	if !on {
		if err := k.DeleteValue(runValueName); err != nil && !errors.Is(err, registry.ErrNotExist) {
			return err
		}
		return nil
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if err := k.SetStringValue(runValueName, `"`+exe+`" -autostart`); err != nil {
		return err
	}
	// Batalkan "dimatikan" dari Task Manager, kalau ada.
	if a, err := registry.OpenKey(registry.CURRENT_USER, approvedKeyPath, registry.SET_VALUE); err == nil {
		_ = a.DeleteValue(runValueName)
		a.Close()
	}
	return nil
}
