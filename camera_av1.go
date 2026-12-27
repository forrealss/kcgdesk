package main

// AV1 dari kamera HP. Pada ketajaman yang sama, AV1 memakai kurang dari separuh
// kuota VP9, jadi dipakai kalau browser HP-nya bisa. GStreamer di Ubuntu bisa
// membuka AV1 tapi tidak bisa menerimanya langsung dari paket RTP; jadi paketnya
// disusun di sini jadi gambar utuh, lalu dibungkus ulang untuk rtpgstdepay.

import (
	"encoding/binary"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
)

// av1Patience: batas menunggu paket yang hilang atau terlambat.
const av1Patience = 200 * time.Millisecond

type av1Frame struct {
	ts   uint32
	data []byte // satu gambar (temporal unit), termasuk pembukanya
}

// av1Frames menyusun paket AV1 jadi gambar utuh, berurutan.
type av1Frames struct {
	depay codecs.AV1Depacketizer
	have  bool
	next  uint16 // nomor paket yang ditunggu
	pkts  map[uint16]*rtp.Packet
	since time.Time // sejak kapan ditunggu; nol = tidak ada yang ditunggu
	ts    uint32
	buf   []byte // gambar yang sedang disusun
	bad   bool   // gambar ini tidak lengkap: dibuang
}

func (a *av1Frames) push(p *rtp.Packet, now time.Time) (out []av1Frame) {
	if len(p.Payload) == 0 {
		return nil
	}
	if !a.have {
		a.have, a.next, a.bad, a.pkts = true, p.SequenceNumber, true, map[uint16]*rtp.Packet{}
	}
	if d := int16(p.SequenceNumber - a.next); d < 0 {
		return nil // terlambat, atau dikirim dua kali
	}
	a.pkts[p.SequenceNumber] = p
	for len(a.pkts) > 0 {
		q := a.pkts[a.next]
		if q == nil {
			if a.since.IsZero() {
				a.since = now
			}
			if now.Sub(a.since) < av1Patience && len(a.pkts) < 500 {
				break
			}
			for a.pkts[a.next] == nil { // tidak akan datang: lewati
				a.next++
			}
			a.bad = true
			continue
		}
		a.since = time.Time{}
		delete(a.pkts, a.next)
		a.next++
		if q.Timestamp != a.ts || a.buf == nil { // gambar baru
			a.bad = a.bad && q.Payload[0]&0x80 != 0 // Z: sambungan paket sebelumnya, yang tidak ada
			a.ts, a.buf = q.Timestamp, []byte{}
		}
		b, err := a.depay.Unmarshal(q.Payload)
		a.bad = a.bad || err != nil
		a.buf = append(a.buf, b...)
		if q.Marker {
			if !a.bad && len(a.buf) > 0 {
				out = append(out, av1Frame{a.ts, append([]byte{0x12, 0}, a.buf...)}) // temporal delimiter
			}
			a.buf, a.bad = nil, false
		}
	}
	return out
}

// av1Sink: kamera virtual yang menerima paket AV1.
type av1Sink struct {
	micSink
	frames av1Frames
	seq    uint16
}

// gstChunk: isi satu paket di 127.0.0.1.
const gstChunk = 8000

func (s *av1Sink) Write(b []byte) error {
	p := &rtp.Packet{}
	if err := p.Unmarshal(b); err != nil {
		return err
	}
	for _, f := range s.frames.push(p, time.Now()) {
		for off := 0; off < len(f.data); off += gstChunk {
			end := min(off+gstChunk, len(f.data))
			s.seq++
			// Kepala rtpgstpay: 4 byte tanda (nol), lalu letak potongan ini.
			body := append(binary.BigEndian.AppendUint32(make([]byte, 4, 8+end-off), uint32(off)), f.data[off:end]...)
			raw, err := (&rtp.Packet{Header: rtp.Header{Version: 2, Marker: end == len(f.data), PayloadType: cameraPayloadType,
				SequenceNumber: s.seq, Timestamp: f.ts, SSRC: cameraSSRC}, Payload: body}).Marshal()
			if err != nil {
				return err
			}
			if err := s.micSink.Write(raw); err != nil {
				return err
			}
		}
	}
	return nil
}
