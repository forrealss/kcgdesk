package main

// Layar dan input komputer yang di-remote, dipisah per sistem operasi:
//   - Linux:   portal GNOME (RemoteDesktop + ScreenCast), lihat portal.go
//   - Windows: SendInput + ukuran layar utama, lihat desktop_windows.go

// Stream: layar yang sedang dibagikan.
type Stream struct {
	NodeID        uint32 // Linux: node PipeWire dari portal
	Width, Height int32  // ukuran layar (piksel); dipakai untuk skala pointer dan video
}

type desktop interface {
	screenSession // Open/CloseSession: layar dibagikan hanya selama ada viewer

	CurrentStream() Stream
	// nx, ny 0..1 relatif terhadap layar yang dibagikan.
	PointerMotion(nx, ny float64) error
	// button: kode BTN_* evdev (0x110 kiri, 0x111 kanan, 0x112 tengah, ...).
	PointerButton(button int32, pressed bool) error
	// Scroll halus dalam piksel (geser dua jari di HP); finish = jari diangkat.
	PointerAxis(dx, dy float64, finish bool) error
	// axis 0 = vertikal, 1 = horizontal; steps positif = bawah/kanan.
	PointerAxisDiscrete(axis uint32, steps int32) error
	// code: kode KEY_* evdev (posisi fisik tombol, dari KeyboardEvent.code).
	KeyboardKeycode(code int32, pressed bool) error
	// TypeRune mengetik satu karakter (teks dari keyboard HP), apa pun layoutnya.
	TypeRune(r rune) error
}
