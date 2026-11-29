package main

// Input dari browser (lewat data channel WebRTC) diteruskan ke portal
// RemoteDesktop. Keyboard memakai KeyboardEvent.code (posisi fisik tombol),
// diterjemahkan ke keycode evdev, jadi layout keyboard ditentukan di sisi Ubuntu.

import (
	"encoding/json"
	"log"
	"sync"
)

type inputMsg struct {
	T  string  `json:"t"` // m=gerak, b=tombol mouse, w=scroll, k=keyboard, c=teks
	S  string  `json:"s"` // teks dari keyboard virtual HP
	X  float64 `json:"x"` // 0..1 relatif terhadap layar
	Y  float64 `json:"y"`
	B  int     `json:"b"` // MouseEvent.button
	D  bool    `json:"d"` // true=ditekan
	SX int32   `json:"sx"`
	SY int32   `json:"sy"`
	DX float64 `json:"dx"` // scroll halus (piksel)
	DY float64 `json:"dy"`
	F  bool    `json:"f"` // akhir gestur scroll
	C  string  `json:"c"` // KeyboardEvent.code
}

type inputHandler struct {
	p       *Portal
	mu      sync.Mutex
	keys    map[int32]bool
	buttons map[int32]bool
	warned  bool
}

func newInputHandler(p *Portal) *inputHandler {
	return &inputHandler{p: p, keys: map[int32]bool{}, buttons: map[int32]bool{}}
}

func (h *inputHandler) handle(data []byte) {
	var m inputMsg
	if err := json.Unmarshal(data, &m); err != nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	var err error
	switch m.T {
	case "m":
		x := clamp01(m.X) * float64(h.p.Stream.Width-1)
		y := clamp01(m.Y) * float64(h.p.Stream.Height-1)
		err = h.p.PointerMotionAbs(x, y)
	case "b":
		btn, ok := mouseButtons[m.B]
		if !ok || h.buttons[btn] == m.D {
			return
		}
		h.buttons[btn] = m.D
		err = h.p.PointerButton(btn, m.D)
	case "w":
		if m.SY != 0 {
			err = h.p.PointerAxisDiscrete(0, clampSteps(m.SY))
		}
		if m.SX != 0 && err == nil {
			err = h.p.PointerAxisDiscrete(1, clampSteps(m.SX))
		}
	case "s":
		err = h.p.PointerAxis(clampAxis(m.DX), clampAxis(m.DY), m.F)
	case "k":
		code, ok := keyCodes[m.C]
		if !ok || h.keys[code] == m.D {
			return
		}
		h.keys[code] = m.D
		err = h.p.KeyboardKeycode(code, m.D)
	case "c":
		for i, r := range []rune(m.S) {
			if i >= 64 || err != nil { // batasi panjang per pesan
				break
			}
			ks := runeToKeysym(r)
			if err = h.p.KeyboardKeysym(ks, true); err == nil {
				err = h.p.KeyboardKeysym(ks, false)
			}
		}
	}
	if err != nil && !h.warned {
		log.Printf("input: %v", err)
		h.warned = true
	}
}

// releaseAll dipanggil saat viewer putus, supaya tidak ada tombol "nyangkut".
func (h *inputHandler) releaseAll() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for code, down := range h.keys {
		if down {
			_ = h.p.KeyboardKeycode(code, false)
		}
	}
	for btn, down := range h.buttons {
		if down {
			_ = h.p.PointerButton(btn, false)
		}
	}
	h.keys = map[int32]bool{}
	h.buttons = map[int32]bool{}
}

// runeToKeysym: Latin-1 langsung sama dengan keysym-nya; karakter Unicode
// lain memakai bentuk 0x01000000 + codepoint (aturan keysym X11).
func runeToKeysym(r rune) int32 {
	switch {
	case r == '\n' || r == '\r':
		return 0xff0d // Return
	case r == '\t':
		return 0xff09 // Tab
	case (r >= 0x20 && r <= 0x7e) || (r >= 0xa0 && r <= 0xff):
		return int32(r)
	default:
		return 0x01000000 | int32(r)
	}
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func clampAxis(v float64) float64 {
	if v > 500 {
		return 500
	}
	if v < -500 {
		return -500
	}
	return v
}

func clampSteps(v int32) int32 {
	if v > 10 {
		return 10
	}
	if v < -10 {
		return -10
	}
	return v
}

// MouseEvent.button -> BTN_* evdev
var mouseButtons = map[int]int32{
	0: 0x110, // BTN_LEFT
	1: 0x112, // BTN_MIDDLE
	2: 0x111, // BTN_RIGHT
	3: 0x113, // BTN_SIDE (back)
	4: 0x114, // BTN_EXTRA (forward)
}

// KeyboardEvent.code -> KEY_* evdev (linux/input-event-codes.h)
var keyCodes = map[string]int32{
	"Escape": 1, "Digit1": 2, "Digit2": 3, "Digit3": 4, "Digit4": 5, "Digit5": 6,
	"Digit6": 7, "Digit7": 8, "Digit8": 9, "Digit9": 10, "Digit0": 11,
	"Minus": 12, "Equal": 13, "Backspace": 14, "Tab": 15,
	"KeyQ": 16, "KeyW": 17, "KeyE": 18, "KeyR": 19, "KeyT": 20, "KeyY": 21,
	"KeyU": 22, "KeyI": 23, "KeyO": 24, "KeyP": 25,
	"BracketLeft": 26, "BracketRight": 27, "Enter": 28, "ControlLeft": 29,
	"KeyA": 30, "KeyS": 31, "KeyD": 32, "KeyF": 33, "KeyG": 34, "KeyH": 35,
	"KeyJ": 36, "KeyK": 37, "KeyL": 38,
	"Semicolon": 39, "Quote": 40, "Backquote": 41, "ShiftLeft": 42, "Backslash": 43,
	"KeyZ": 44, "KeyX": 45, "KeyC": 46, "KeyV": 47, "KeyB": 48, "KeyN": 49, "KeyM": 50,
	"Comma": 51, "Period": 52, "Slash": 53, "ShiftRight": 54, "NumpadMultiply": 55,
	"AltLeft": 56, "Space": 57, "CapsLock": 58,
	"F1": 59, "F2": 60, "F3": 61, "F4": 62, "F5": 63, "F6": 64, "F7": 65, "F8": 66,
	"F9": 67, "F10": 68, "NumLock": 69, "ScrollLock": 70,
	"Numpad7": 71, "Numpad8": 72, "Numpad9": 73, "NumpadSubtract": 74,
	"Numpad4": 75, "Numpad5": 76, "Numpad6": 77, "NumpadAdd": 78,
	"Numpad1": 79, "Numpad2": 80, "Numpad3": 81, "Numpad0": 82, "NumpadDecimal": 83,
	"IntlBackslash": 86, "F11": 87, "F12": 88,
	"NumpadEnter": 96, "ControlRight": 97, "NumpadDivide": 98, "PrintScreen": 99, "AltRight": 100,
	"Home": 102, "ArrowUp": 103, "PageUp": 104, "ArrowLeft": 105, "ArrowRight": 106,
	"End": 107, "ArrowDown": 108, "PageDown": 109, "Insert": 110, "Delete": 111,
	"Pause": 119, "MetaLeft": 125, "MetaRight": 126, "ContextMenu": 127,
}
