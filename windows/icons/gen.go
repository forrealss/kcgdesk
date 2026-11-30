//go:build ignore

// gen menggambar ikon kcgdesk (sama dengan ui/kcgdesk.svg) dan menulis file
// .ico untuk versi Windows:
//
//	kcgdesk.ico         ikon aplikasi, installer, dan tray
//	kcgdesk-active.ico  ikon tray saat PC sedang di-remote (titik merah)
//
// Jalankan dari folder repo: go run windows/icons/gen.go
// Tanpa dependensi: bentuknya digambar langsung dengan supersampling 8x8.
package main

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/png"
	"log"
	"math"
	"os"
)

type rgb struct{ r, g, b float64 }

var (
	top    = rgb{0x4a, 0x90, 0xe2}
	bottom = rgb{0x1f, 0x5f, 0xb3}
	white  = rgb{255, 255, 255}
	red    = rgb{0xe5, 0x38, 0x3b}
)

// Bentuk dalam koordinat viewBox 128x128 SVG.
func inRoundRect(x, y, x0, y0, x1, y1, r float64) bool {
	if x < x0 || x > x1 || y < y0 || y > y1 {
		return false
	}
	cx := math.Max(x0+r, math.Min(x, x1-r))
	cy := math.Max(y0+r, math.Min(y, y1-r))
	return math.Hypot(x-cx, y-cy) <= r
}

func segDist(px, py, ax, ay, bx, by float64) float64 {
	dx, dy := bx-ax, by-ay
	t := ((px-ax)*dx + (py-ay)*dy) / (dx*dx + dy*dy)
	t = math.Max(0, math.Min(1, t))
	return math.Hypot(px-(ax+t*dx), py-(ay+t*dy))
}

var cursor = [][2]float64{{56, 43}, {56, 71}, {62.5, 64.5}, {68, 76}, {73, 73.5}, {67.5, 62}, {77, 62}}

func inPolygon(x, y float64, pts [][2]float64) bool {
	in := false
	for i, j := 0, len(pts)-1; i < len(pts); j, i = i, i+1 {
		a, b := pts[i], pts[j]
		if (a[1] > y) != (b[1] > y) && x < (b[0]-a[0])*(y-a[1])/(b[1]-a[1])+a[0] {
			in = !in
		}
	}
	return in
}

func nearPolygon(x, y float64, pts [][2]float64, half float64) bool {
	for i, j := 0, len(pts)-1; i < len(pts); j, i = i, i+1 {
		if segDist(x, y, pts[j][0], pts[j][1], pts[i][0], pts[i][1]) <= half {
			return true
		}
	}
	return false
}

// paint: warna lapisan teratas di titik (x, y); ok=false kalau transparan.
func paint(x, y float64, active bool) (rgb, bool) {
	if active {
		if d := math.Hypot(x-101, y-101); d <= 17 {
			return red, true
		} else if d <= 24 {
			return white, true
		}
	}
	var c rgb
	ok := false
	if inRoundRect(x, y, 8, 8, 120, 120, 26) {
		t := (y - 8) / 112
		c, ok = rgb{top.r + (bottom.r-top.r)*t, top.g + (bottom.g-top.g)*t, top.b + (bottom.b-top.b)*t}, true
	}
	// monitor: kotak bergaris 7 (x 25..103, y 32..84, sudut 7)
	if inRoundRect(x, y, 21.5, 28.5, 106.5, 87.5, 10.5) && !inRoundRect(x, y, 28.5, 35.5, 99.5, 80.5, 3.5) {
		c, ok = white, true
	}
	// kaki monitor
	if segDist(x, y, 64, 84, 64, 97) <= 3.5 || segDist(x, y, 50, 99, 78, 99) <= 3.5 {
		c, ok = white, true
	}
	// kursor: isi putih, garis tepi biru
	if inPolygon(x, y, cursor) {
		c, ok = white, true
	}
	if nearPolygon(x, y, cursor, 0.75) {
		c, ok = bottom, true
	}
	return c, ok
}

func render(size int, active bool) *image.NRGBA {
	const n = 8
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	scale := 128 / float64(size)
	for py := 0; py < size; py++ {
		for px := 0; px < size; px++ {
			var r, g, b, a float64
			for sy := 0; sy < n; sy++ {
				for sx := 0; sx < n; sx++ {
					x := (float64(px) + (float64(sx)+0.5)/n) * scale
					y := (float64(py) + (float64(sy)+0.5)/n) * scale
					if c, ok := paint(x, y, active); ok {
						r, g, b, a = r+c.r, g+c.g, b+c.b, a+1
					}
				}
			}
			if a == 0 {
				continue
			}
			img.SetNRGBA(px, py, color.NRGBA{uint8(r / a), uint8(g / a), uint8(b / a), uint8(a / (n * n) * 255)})
		}
	}
	return img
}

// dib: gambar 32-bit (BGRA, baris dari bawah) + mask AND, format ikon klasik.
func dib(img *image.NRGBA) []byte {
	s := img.Rect.Dx()
	var buf bytes.Buffer
	maskRow := (s + 31) / 32 * 4
	hdr := struct {
		Size                   uint32
		Width, Height          int32
		Planes, BitCount       uint16
		Compression, SizeImage uint32
		XPels, YPels           int32
		ClrUsed, ClrImportant  uint32
	}{40, int32(s), int32(2 * s), 1, 32, 0, uint32(s*s*4 + maskRow*s), 0, 0, 0, 0}
	_ = binary.Write(&buf, binary.LittleEndian, hdr)
	for y := s - 1; y >= 0; y-- {
		for x := 0; x < s; x++ {
			c := img.NRGBAAt(x, y)
			buf.Write([]byte{c.B, c.G, c.R, c.A})
		}
	}
	for y := s - 1; y >= 0; y-- {
		row := make([]byte, maskRow)
		for x := 0; x < s; x++ {
			if img.NRGBAAt(x, y).A == 0 {
				row[x/8] |= 0x80 >> (x % 8)
			}
		}
		buf.Write(row)
	}
	return buf.Bytes()
}

func writeICO(path string, active bool) {
	sizes := []int{16, 20, 24, 32, 40, 48, 64, 256}
	var images [][]byte
	for _, s := range sizes {
		img := render(s, active)
		if s == 256 { // ukuran besar disimpan sebagai PNG (didukung sejak Vista)
			var b bytes.Buffer
			if err := png.Encode(&b, img); err != nil {
				log.Fatal(err)
			}
			images = append(images, b.Bytes())
		} else {
			images = append(images, dib(img))
		}
	}
	var out bytes.Buffer
	_ = binary.Write(&out, binary.LittleEndian, [3]uint16{0, 1, uint16(len(sizes))})
	offset := 6 + 16*len(sizes)
	for i, s := range sizes {
		dim := byte(s)
		if s == 256 {
			dim = 0
		}
		out.Write([]byte{dim, dim, 0, 0})
		_ = binary.Write(&out, binary.LittleEndian, [2]uint16{1, 32})
		_ = binary.Write(&out, binary.LittleEndian, [2]uint32{uint32(len(images[i])), uint32(offset)})
		offset += len(images[i])
	}
	for _, b := range images {
		out.Write(b)
	}
	if err := os.WriteFile(path, out.Bytes(), 0o644); err != nil {
		log.Fatal(err)
	}
	log.Printf("%s: %d byte", path, out.Len())
}

func main() {
	writeICO("windows/kcgdesk.ico", false)
	writeICO("windows/kcgdesk-active.ico", true)
	// pratinjau untuk dicek mata
	for name, active := range map[string]bool{"preview.png": false, "preview-active.png": true} {
		f, err := os.Create(os.TempDir() + "/kcgdesk-icon-" + name)
		if err != nil {
			log.Fatal(err)
		}
		_ = png.Encode(f, render(256, active))
		f.Close()
	}
}
