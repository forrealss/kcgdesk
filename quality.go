package main

// Preset kualitas yang bisa dipilih dari viewer, seperti pilihan "kualitas
// terbaik / seimbang / respons tercepat" di RustDesk dan AnyDesk.

import (
	"bytes"
	"encoding/json"
	"log"

	"github.com/pion/webrtc/v4"
)

type profile struct {
	Kbps, FPS, MaxWidth int // MaxWidth 0 = resolusi asli
}

var profiles = map[string]profile{
	"hemat":    {Kbps: 1500, FPS: 15, MaxWidth: 1280}, // data seluler / sinyal lemah
	"seimbang": {Kbps: 4000, FPS: 30, MaxWidth: 1920},
	"tajam":    {Kbps: 10000, FPS: 60, MaxWidth: 0}, // Wi-Fi bagus
}

// qualityRequest mengenali pesan {"t":"q","p":"<preset>"} dari data channel.
func qualityRequest(data []byte) (string, bool) {
	if !bytes.Contains(data, []byte(`"t":"q"`)) {
		return "", false
	}
	var m struct {
		T string `json:"t"`
		P string `json:"p"`
	}
	if err := json.Unmarshal(data, &m); err != nil || m.T != "q" {
		return "", false
	}
	return m.P, true
}

// setQuality menerapkan preset lalu membalas viewer dengan preset yang aktif.
// Pipeline dipakai bersama, jadi preset berlaku untuk semua viewer.
func (s *server) setQuality(name string, dc *webrtc.DataChannel) {
	p, ok := profiles[name]
	if !ok {
		return
	}
	changed, err := s.capt.SetProfile(p.Kbps, p.FPS, p.MaxWidth)
	if err != nil {
		log.Printf("kualitas %s: %v", name, err)
		return
	}
	if changed {
		log.Printf("kualitas: %s (%d kbps, %d fps)", name, p.Kbps, p.FPS)
	}
	_ = dc.SendText(`{"t":"q","p":"` + name + `"}`)
}
