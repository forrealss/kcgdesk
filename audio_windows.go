//go:build windows

package main

// Suara dan mic belum ada di versi Windows: menangkap suara butuh WASAPI
// loopback, dan mic virtual butuh driver kabel audio virtual (mis. VB-CABLE).
// Viewer menampilkan tombol Suara/Mic sebagai tidak tersedia.

func newAudioBackend() audioBackend { return noAudio{} }
