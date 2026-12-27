//go:build linux

package main

// Baterai lewat UPower, sumber yang sama dengan ikon baterai di GNOME.

import (
	"math"

	"github.com/godbus/dbus/v5"
)

const batteryPath = powerPath + "/devices/DisplayDevice"

// newBatteryReader: conn = system bus; nil = tidak bisa dihubungi.
func newBatteryReader(conn *dbus.Conn) batteryReader {
	if conn == nil {
		return nil
	}
	return func() (batteryInfo, bool) {
		var dev map[string]dbus.Variant
		var onBattery dbus.Variant
		const props = "org.freedesktop.DBus.Properties"
		if callTimeout(conn, powerDest, batteryPath, props+".GetAll", powerDest+".Device").Store(&dev) != nil ||
			callTimeout(conn, powerDest, powerPath, props+".Get", powerDest, "OnBattery").Store(&onBattery) != nil {
			return batteryInfo{}, false
		}
		return upowerBattery(dev, onBattery)
	}
}

// Nilai Device.Type dan Device.State di UPower.
const (
	upTypeBattery   = 2
	upStateCharging = 1
)

func upowerBattery(dev map[string]dbus.Variant, onBattery dbus.Variant) (batteryInfo, bool) {
	kind, _ := dev["Type"].Value().(uint32)
	present, _ := dev["IsPresent"].Value().(bool)
	pct, ok := dev["Percentage"].Value().(float64)
	if kind != upTypeBattery || !present || !ok {
		return batteryInfo{}, false
	}
	state, _ := dev["State"].Value().(uint32)
	drain, _ := onBattery.Value().(bool)
	left, _ := dev["TimeToEmpty"].Value().(int64) // detik
	b := batteryInfo{Pct: int(math.Round(pct)), Plugged: !drain, Charging: state == upStateCharging}
	if drain {
		b.Minutes = int(left / 60)
	}
	return b, true
}
