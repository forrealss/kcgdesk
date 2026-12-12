package main

// HTTPS di port yang sama dengan HTTP. Browser hanya mengizinkan mic di
// halaman "aman" (HTTPS atau localhost), jadi viewer juga bisa dibuka lewat
// https://<alamat>:8090/. Byte pertama tiap koneksi menentukan jalurnya:
// 0x16 = awal handshake TLS, selain itu HTTP biasa.
//
// Sertifikatnya dibuat sendiri (self-signed) dan disimpan di folder config
// kcgdesk, jadi browser menampilkan peringatan; setelah disetujui, halaman
// dianggap aman dan mic bisa dipakai. Chrome hanya mengingat persetujuan itu
// seminggu, jadi peringatannya muncul lagi sesekali.

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// connQueue: listener yang diisi dari luar (hasil pemilahan splitTLS).
type connQueue struct {
	ch   chan net.Conn
	addr net.Addr
	done chan struct{}
	once sync.Once
}

func newConnQueue(addr net.Addr) *connQueue {
	return &connQueue{ch: make(chan net.Conn), addr: addr, done: make(chan struct{})}
}

func (q *connQueue) Accept() (net.Conn, error) {
	select {
	case c := <-q.ch:
		return c, nil
	case <-q.done:
		return nil, net.ErrClosed
	}
}

func (q *connQueue) Close() error {
	q.once.Do(func() { close(q.done) })
	return nil
}

func (q *connQueue) Addr() net.Addr { return q.addr }

// splitTLS memilah koneksi dari ln menjadi HTTP biasa (plain) dan TLS
// (secure, masih mentah: bungkus dengan tls.NewListener). Keduanya ditutup
// begitu ln ditutup.
func splitTLS(ln net.Listener) (plain, secure *connQueue) {
	plain, secure = newConnQueue(ln.Addr()), newConnQueue(ln.Addr())
	go func() {
		defer plain.Close()
		defer secure.Close()
		for {
			c, err := ln.Accept()
			if err != nil {
				// seperti http.Server: error sementara (mis. kehabisan fd) dicoba lagi
				if te, ok := err.(interface{ Temporary() bool }); ok && te.Temporary() {
					time.Sleep(50 * time.Millisecond)
					continue
				}
				return
			}
			go sortConn(c, plain, secure)
		}
	}()
	return plain, secure
}

// sortConn membaca byte pertama (maks. 10 detik), lalu menyerahkan koneksi
// (byte itu dikembalikan) ke jalur yang sesuai.
func sortConn(c net.Conn, plain, secure *connQueue) {
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	var b [1]byte
	if _, err := io.ReadFull(c, b[:]); err != nil {
		c.Close()
		return
	}
	_ = c.SetReadDeadline(time.Time{})
	q := plain
	if b[0] == 0x16 { // TLS: record handshake
		q = secure
	}
	select {
	case q.ch <- &peekedConn{Conn: c, first: b[0], pending: true}:
	case <-q.done:
		c.Close()
	}
}

// peekedConn: koneksi yang byte pertamanya sudah dibaca sortConn.
type peekedConn struct {
	net.Conn
	first   byte
	pending bool
}

func (c *peekedConn) Read(p []byte) (int, error) {
	if c.pending && len(p) > 0 {
		c.pending = false
		p[0] = c.first
		return 1, nil
	}
	return c.Conn.Read(p)
}

// selfSignedTLS memuat sertifikat dari dir, atau membuat yang baru kalau
// belum ada, hampir kedaluwarsa, atau tidak memuat alamat ip.
func selfSignedTLS(dir string, ip net.IP) (*tls.Config, error) {
	certFile, keyFile := filepath.Join(dir, "tls-cert.pem"), filepath.Join(dir, "tls-key.pem")
	if cert, err := tls.LoadX509KeyPair(certFile, keyFile); err == nil && certUsable(cert, ip) {
		return tlsConfig(cert), nil
	}
	cert, certPEM, keyPEM, err := newSelfSigned(ip, time.Now())
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if err := writeAtomic(keyFile, keyPEM); err != nil { // izin 0600
		return nil, err
	}
	if err := writeAtomic(certFile, certPEM); err != nil {
		return nil, err
	}
	return tlsConfig(cert), nil
}

func tlsConfig(cert tls.Certificate) *tls.Config {
	return &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
}

func certUsable(cert tls.Certificate, ip net.IP) bool {
	if len(cert.Certificate) == 0 {
		return false
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil || time.Until(leaf.NotAfter) < 30*24*time.Hour {
		return false
	}
	if ip == nil || ip.IsUnspecified() {
		return true
	}
	for _, a := range leaf.IPAddresses {
		if a.Equal(ip) {
			return true
		}
	}
	return false
}

// newSelfSigned membuat sertifikat ECDSA P-256 untuk ip (kalau spesifik),
// 127.0.0.1, dan nama komputer. Masa berlaku 397 hari (batas yang diterima
// browser); dibuat ulang otomatis menjelang habis.
func newSelfSigned(ip net.IP, now time.Time) (tls.Certificate, []byte, []byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, nil, nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return tls.Certificate{}, nil, nil, err
	}
	ips := []net.IP{net.IPv4(127, 0, 0, 1)}
	if ip != nil && !ip.IsUnspecified() && !ip.IsLoopback() {
		ips = append([]net.IP{ip}, ips...)
	}
	names := []string{"localhost"}
	if h, err := os.Hostname(); err == nil && h != "" {
		names = append([]string{h}, names...)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "kcgdesk", Organization: []string{"kcgdesk"}},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.AddDate(0, 0, 397),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IPAddresses:           ips,
		DNSNames:              names,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, nil, nil, err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return tls.Certificate{}, nil, nil, err
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	return cert, certPEM, keyPEM, err
}
