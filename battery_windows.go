//go:build windows

package main

import "unsafe"

var procGetSystemPowerStatus = kernel32.NewProc("GetSystemPowerStatus")

func readBattery() (batteryInfo, bool) {
	var st systemPowerStatus
	if r, _, _ := procGetSystemPowerStatus.Call(uintptr(unsafe.Pointer(&st))); r == 0 {
		return batteryInfo{}, false
	}
	return st.battery()
}
