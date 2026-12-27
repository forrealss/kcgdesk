package main

import (
	"reflect"
	"testing"
)

func TestBatteryMessage(t *testing.T) {
	for want, b := range map[string]batteryInfo{
		`{"t":"batt","pct":77,"plug":true,"chg":false}`:           {Pct: 77, Plugged: true},
		`{"t":"batt","pct":9,"plug":false,"chg":false,"min":130}`: {Pct: 9, Minutes: 130},
	} {
		if got := batteryMessage(b); got != want {
			t.Errorf("%s, seharusnya %s", got, want)
		}
	}
}

func TestSendBattery(t *testing.T) {
	var got []string
	send := func(m string) { got = append(got, m) }
	s := &server{}
	s.sendBattery(send) // tanpa pembaca baterai
	has := false
	s.battery = func() (batteryInfo, bool) { return batteryInfo{Pct: 50}, has }
	s.sendBattery(send) // PC tanpa baterai
	has = true
	s.sendBattery(send)
	if want := []string{`{"t":"batt","pct":50,"plug":false,"chg":false}`}; !reflect.DeepEqual(got, want) {
		t.Fatalf("terkirim %v", got)
	}
}

func TestWindowsBattery(t *testing.T) {
	const unknown = 0xffffffff
	for _, c := range []struct {
		in   systemPowerStatus
		want batteryInfo
		ok   bool
	}{
		{systemPowerStatus{ACLine: 0, Flag: 1, Percent: 80, Seconds: 7800}, batteryInfo{Pct: 80, Minutes: 130}, true},
		{systemPowerStatus{ACLine: 0, Flag: 0, Percent: 50, Seconds: unknown}, batteryInfo{Pct: 50}, true},
		{systemPowerStatus{ACLine: 1, Flag: 8, Percent: 40, Seconds: unknown}, batteryInfo{Pct: 40, Plugged: true, Charging: true}, true},
		{systemPowerStatus{ACLine: 1, Flag: 1, Percent: 100, Seconds: unknown}, batteryInfo{Pct: 100, Plugged: true}, true},
		{systemPowerStatus{ACLine: 1, Flag: 128, Percent: 255, Seconds: unknown}, batteryInfo{}, false}, // PC desktop
		{systemPowerStatus{ACLine: 255, Flag: 255, Percent: 255, Seconds: unknown}, batteryInfo{}, false},
	} {
		if got, ok := c.in.battery(); got != c.want || ok != c.ok {
			t.Errorf("%+v = %+v %v", c.in, got, ok)
		}
	}
}
