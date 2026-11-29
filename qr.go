package main

import (
	"io"
	"strings"

	"rsc.io/qr"
)

// printQR mencetak QR code ke terminal supaya alamat viewer (beserta token)
// tinggal di-scan kamera HP. Warnanya ANSI 256 eksplisit (hitam di atas
// putih), jadi tetap terbaca di terminal bertema gelap maupun terang.
// Satu karakter "▀" = dua baris modul: atas = warna depan, bawah = latar.
func printQR(w io.Writer, text string) error {
	code, err := qr.Encode(text, qr.L)
	if err != nil {
		return err
	}
	const quiet = 2 // zona kosong di sekeliling QR, wajib agar mudah di-scan
	color := func(black bool) string {
		if black {
			return "16"
		}
		return "231"
	}
	var b strings.Builder
	for y := -quiet; y < code.Size+quiet; y += 2 {
		b.WriteString("  ")
		for x := -quiet; x < code.Size+quiet; x++ {
			b.WriteString("\x1b[38;5;" + color(code.Black(x, y)) + ";48;5;" + color(code.Black(x, y+1)) + "m▀")
		}
		b.WriteString("\x1b[0m\n")
	}
	_, err = io.WriteString(w, b.String())
	return err
}
