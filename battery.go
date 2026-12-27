package main

// Baterai komputer untuk viewer: persentase, dicolok atau tidak, dan sisa
// waktunya. Dibaca berkala selama ada viewer; yang dikirim hanya perubahannya.
//
// Pesan di data channel "input", komputer -> viewer:
//   {"t":"batt","pct":77,"plug":true,"chg":false,"min":130}
// Komputer tanpa baterai tidak mengirim apa pun.

import (
	"encoding/json"
	"time"
)

const batteryTick = 5 * time.Second

type batteryInfo struct {
	Pct      int  `json:"pct"`
	Plugged  bool `json:"plug"`
	Charging bool `json:"chg"`           // dicolok, dan sedang diisi
	Minutes  int  `json:"min,omitempty"` // perkiraan sampai habis (tidak dicolok); 0 = belum diketahui
}

// batteryReader membaca baterai komputer; false = tidak ada baterai.
type batteryReader func() (batteryInfo, bool)

func batteryMessage(b batteryInfo) string {
	m, _ := json.Marshal(struct {
		T string `json:"t"`
		batteryInfo
	}{"batt", b})
	return string(m)
}

// batteryLoop mengabari semua viewer setiap keadaan baterai berubah.
func (s *server) batteryLoop(done <-chan struct{}, every time.Duration) {
	if s.battery == nil {
		return
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-done:
			return
		case <-t.C:
			s.checkBattery()
		}
	}
}

func (s *server) checkBattery() {
	s.mu.Lock()
	idle := len(s.chans) == 0
	s.mu.Unlock()
	if idle {
		return
	}
	b, ok := s.battery()
	if !ok {
		return
	}
	s.mu.Lock()
	last := s.lastBatt
	s.lastBatt = &b
	s.mu.Unlock()
	// Sisa waktu berubah terus; yang baru ikut terkirim saat persennya berubah,
	// atau begitu pertama kali diketahui.
	if last == nil || last.Pct != b.Pct || last.Plugged != b.Plugged || last.Charging != b.Charging ||
		(last.Minutes == 0) != (b.Minutes == 0) {
		s.broadcast(batteryMessage(b))
	}
}

// sendBattery: keadaan baterai untuk viewer yang baru tersambung.
func (s *server) sendBattery(send func(msg string)) {
	if s.battery == nil {
		return
	}
	if b, ok := s.battery(); ok {
		send(batteryMessage(b))
	}
}
