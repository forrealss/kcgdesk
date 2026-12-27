package main

// Kualitas yang bisa dipilih dari viewer: Otomatis (autoquality.go), atau preset
// tetap seperti pilihan "kualitas terbaik / seimbang / respons tercepat" di
// RustDesk dan AnyDesk.
//
// Pesan di data channel "input":
//   - viewer -> komputer: {"t":"q","p":"tajam"}, atau
//     {"t":"q","p":"auto","max":"seimbang","moved":true}
//   - komputer -> viewer: {"t":"q","p":"tajam"}, atau
//     {"t":"q","p":"auto","h":720,"fps":15} setiap tingkatnya berganti

import (
	"bytes"
	"encoding/json"
	"log"
)

type profile struct {
	Kbps, FPS, MaxWidth int // MaxWidth 0 = resolusi asli
	MinQP               int // batas ketajaman (lihat defaultMinQP); 0 = bawaan
}

var profiles = map[string]profile{
	// Data seluler / sinyal lemah. MinQP 28: di 720p teksnya tidak tampak beda
	// dari 20, tapi gambar utuh layar yang diam tinggal separuhnya.
	"hemat":    {Kbps: 1500, FPS: 15, MaxWidth: 1280, MinQP: 28},
	"seimbang": {Kbps: 4000, FPS: 30, MaxWidth: 1920},
	"tajam":    {Kbps: 10000, FPS: 60, MaxWidth: 0}, // Wi-Fi bagus
}

type qualityWish struct {
	T     string `json:"t"`
	P     string `json:"p"`     // preset, atau "auto"
	Max   string `json:"max"`   // auto: preset tertinggi yang boleh dipakai; "ringan" = tingkat terendah; "" = tajam
	Moved bool   `json:"moved"` // auto: viewer baru pindah jaringan
}

// qualityRequest mengenali pesan {"t":"q",...} dari data channel.
func qualityRequest(data []byte) (q qualityWish, ok bool) {
	if !bytes.Contains(data, []byte(`"t":"q"`)) {
		return q, false
	}
	if err := json.Unmarshal(data, &q); err != nil || q.T != "q" {
		return qualityWish{}, false
	}
	return q, true
}

// setQuality menerapkan pilihan viewer id. Gambarnya dipakai bersama, jadi
// pilihan itu berlaku untuk semua viewer, dan semuanya dikabari.
func (s *server) setQuality(id string, want qualityWish) {
	if want.P == "auto" {
		s.setAuto(id, want.Max, want.Moved)
		return
	}
	p, ok := profiles[want.P]
	if !ok {
		return
	}
	s.quality.mu.Lock()
	defer s.quality.mu.Unlock()
	changed, err := s.capt.SetProfile(p, 0)
	if err != nil {
		log.Printf("kualitas %s: %v", want.P, err)
		return
	}
	if changed {
		log.Printf("kualitas: %s (%d kbps, %d fps)", want.P, p.Kbps, p.FPS)
	}
	s.quality.name, s.quality.auto = want.P, nil
	s.broadcast(s.qualityMessage())
}

// qualityMessage: kualitas yang berlaku sekarang. quality.mu dipegang.
func (s *server) qualityMessage() string {
	m := struct {
		T   string `json:"t"`
		P   string `json:"p"`
		H   int    `json:"h,omitempty"` // auto: tinggi gambar dan fps sekarang
		FPS int    `json:"fps,omitempty"`
	}{T: "q", P: s.quality.name}
	if a := s.quality.auto; a != nil {
		p := autoLevels[a.level]
		_, m.H = scaledSize(s.desk.CurrentStream(), p.MaxWidth)
		m.FPS = p.FPS
	}
	b, _ := json.Marshal(m)
	return string(b)
}
