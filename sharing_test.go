package main

import (
	"sync"
	"testing"
	"time"
)

type fakeSession struct {
	mu            sync.Mutex
	open          bool
	opens, closes int
}

func (f *fakeSession) Open(time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.open {
		f.open = true
		f.opens++
	}
	return nil
}

func (f *fakeSession) CloseSession() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.open {
		f.open = false
		f.closes++
	}
}

func (f *fakeSession) state() (open bool, opens, closes int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.open, f.opens, f.closes
}

func TestSharingClosesAfterGrace(t *testing.T) {
	f := &fakeSession{}
	sh := &sharing{p: f, grace: 50 * time.Millisecond}
	_ = sh.Acquire()
	sh.Release()
	if open, _, _ := f.state(); !open {
		t.Fatal("sesi seharusnya masih terbuka selama jeda")
	}
	time.Sleep(120 * time.Millisecond)
	if open, _, closes := f.state(); open || closes != 1 {
		t.Fatalf("sesi seharusnya tertutup setelah jeda (open=%v closes=%d)", open, closes)
	}
}

func TestSharingReconnectDuringGraceKeepsSession(t *testing.T) {
	f := &fakeSession{}
	sh := &sharing{p: f, grace: 50 * time.Millisecond}
	_ = sh.Acquire()
	sh.Release()
	_ = sh.Acquire() // sambung lagi sebelum jeda habis
	time.Sleep(120 * time.Millisecond)
	if open, opens, closes := f.state(); !open || opens != 1 || closes != 0 {
		t.Fatalf("sesi seharusnya dipakai terus (open=%v opens=%d closes=%d)", open, opens, closes)
	}
}

func TestSharingLogoutClosesImmediately(t *testing.T) {
	f := &fakeSession{}
	sh := &sharing{p: f, grace: time.Hour}
	_ = sh.Acquire()
	sh.ReleaseNow()
	if open, _, closes := f.state(); open || closes != 1 {
		t.Fatalf("Keluar seharusnya langsung menutup sesi (open=%v closes=%d)", open, closes)
	}
}

func TestSharingStaysOpenWhileOthersConnected(t *testing.T) {
	f := &fakeSession{}
	sh := &sharing{p: f, grace: 10 * time.Millisecond}
	_ = sh.Acquire() // HP
	_ = sh.Acquire() // laptop lain
	sh.ReleaseNow()  // HP keluar
	time.Sleep(40 * time.Millisecond)
	if open, _, _ := f.state(); !open {
		t.Fatal("sesi harus tetap terbuka selama masih ada viewer lain")
	}
}
