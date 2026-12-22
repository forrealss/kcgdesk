//go:build windows

package main

// Encoder Windows: ffmpeg.exe (dibawa installer) menangkap layar utama lewat
// ddagrab (Desktop Duplication), meng-encode H.264 dengan encoder GPU kalau
// ada (NVIDIA/Intel/AMD/Media Foundation) atau CPU, lalu mengirim RTP ke
// 127.0.0.1. Encoder yang bisa dipakai diuji sekali saat kcgdesk menyala;
// kalau satu encoder gagal terus saat dipakai, otomatis pindah ke berikutnya.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// firstFrameWait: ffmpeg.exe pertama kali jalan bisa lama (dipindai antivirus,
// menyiapkan encoder GPU).
const firstFrameWait = 12 * time.Second

type ffmpegStarter struct {
	path   string
	desk   *winDesktop
	want   string // "auto" atau satu nama encoder
	stderr io.Writer

	probed chan struct{} // ditutup setelah uji encoder selesai
	encs   []ffmpegEncoder

	mu     sync.Mutex
	encIdx int
	source string // ddagrab atau gdigrab
	fails  int    // gagal berturut-turut tanpa satu paket pun
}

func newFFmpegStarter(desk *winDesktop, want string) (*ffmpegStarter, error) {
	if want != "auto" && !slices.Contains(ffmpegEncoderNames(), want) {
		return nil, fmt.Errorf("encoder %q tidak dikenal (pilih auto, %s)", want, strings.Join(ffmpegEncoderNames(), ", "))
	}
	path := findFFmpeg()
	if path == "" {
		return nil, errors.New("ffmpeg.exe tidak ditemukan di folder kcgdesk; pasang ulang kcgdesk")
	}
	f := &ffmpegStarter{path: path, desk: desk, want: want, stderr: &logLines{prefix: "ffmpeg: "},
		probed: make(chan struct{}), source: "ddagrab"}
	go f.probe()
	return f, nil
}

func findFFmpeg() string {
	if exe, err := os.Executable(); err == nil {
		dir := filepath.Dir(exe)
		for _, p := range []string{filepath.Join(dir, "ffmpeg", "ffmpeg.exe"), filepath.Join(dir, "ffmpeg.exe")} {
			if _, err := os.Stat(p); err == nil {
				return p
			}
		}
	}
	if p, err := exec.LookPath("ffmpeg.exe"); err == nil {
		return p
	}
	return ""
}

// hiddenProc: proses anak tanpa jendela konsol.
func hiddenProc() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
}

func (f *ffmpegStarter) probe() {
	defer close(f.probed)
	start := time.Now()
	run := func(args []string) ([]byte, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, f.path, args...)
		cmd.SysProcAttr = hiddenProc()
		return cmd.CombinedOutput()
	}
	encs, notes := probeFFmpegEncoders(run, f.want)
	for _, n := range notes {
		log.Printf("capture: %s", n)
	}
	var names []string
	for _, e := range encs {
		names = append(names, e.Name)
	}
	log.Printf("capture: encoder yang bisa dipakai: %v (diuji dalam %s)", names, time.Since(start).Round(100*time.Millisecond))
	f.encs = encs
}

// Encoder: nama codec yang sedang dipakai, untuk panel kontrol.
func (f *ffmpegStarter) Encoder() string {
	select {
	case <-f.probed:
	default:
		return "menguji…"
	}
	if len(f.encs) == 0 {
		return "tidak ada"
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.encs[f.encIdx].Codec
}

func (f *ffmpegStarter) Start(p encodeParams) (rtpStream, error) {
	if err := f.desk.blocked(); err != nil {
		return nil, err
	}
	<-f.probed
	if len(f.encs) == 0 {
		return nil, errors.New("tidak ada encoder H.264 yang bisa dipakai (lihat log kcgdesk)")
	}
	f.mu.Lock()
	enc, src := f.encs[f.encIdx], f.source
	f.mu.Unlock()

	conn, port, err := listenRTP()
	if err != nil {
		return nil, err
	}
	input := ddagrabInput(p)
	if src == "gdigrab" {
		st := f.desk.CurrentStream()
		input = gdigrabInput(p, st.Width, st.Height)
	}
	cmd := exec.Command(f.path, ffmpegArgs(input, enc, p, port)...)
	cmd.SysProcAttr = hiddenProc()
	cmd.Stderr = f.stderr
	return startUDPRTP(cmd, conn, "ffmpeg "+src+" + "+enc.Codec, addToJob,
		func(got bool) { f.exited(enc.Name, src, got) })
}

// exited dipanggil saat ffmpeg berhenti sendiri. Dua kali gagal tanpa satu
// paket pun (dan bukan karena layar terkunci) = pindah encoder; kalau semua
// encoder gagal dengan ddagrab, pindah ke gdigrab.
func (f *ffmpegStarter) exited(enc, src string, got bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if got {
		f.fails = 0
		return
	}
	if f.desk.blocked() != nil {
		return // gagal karena layar terkunci / UAC, bukan salah encoder
	}
	if f.fails++; f.fails < 2 {
		return
	}
	f.fails = 0
	if f.encIdx+1 < len(f.encs) {
		f.encIdx++
		log.Printf("capture: %s + %s gagal 2 kali; pindah ke encoder %s", src, enc, f.encs[f.encIdx].Name)
		return
	}
	f.encIdx = 0
	if f.source == "ddagrab" {
		f.source = "gdigrab"
		log.Printf("capture: ddagrab gagal dengan semua encoder; pindah ke gdigrab (lebih lambat)")
	} else {
		f.source = "ddagrab"
		log.Printf("capture: gdigrab juga gagal; ulangi dari ddagrab")
	}
}

// Job object: proses ffmpeg ikut mati kalau kcgdesk mati (termasuk dipaksa).
var (
	jobOnce sync.Once
	job     windows.Handle
)

func addToJob(cmd *exec.Cmd) {
	jobOnce.Do(func() {
		h, err := windows.CreateJobObject(nil, nil)
		if err != nil {
			return
		}
		var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
		info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
		if _, err := windows.SetInformationJobObject(h, windows.JobObjectExtendedLimitInformation,
			uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
			windows.CloseHandle(h)
			return
		}
		job = h
	})
	if job == 0 || cmd.Process == nil {
		return
	}
	ph, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid))
	if err != nil {
		return
	}
	defer windows.CloseHandle(ph)
	_ = windows.AssignProcessToJobObject(job, ph)
}
