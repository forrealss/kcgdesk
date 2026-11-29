// Package web berisi halaman viewer. Dipakai agent kcgdesk (mode LAN) dan
// kcgdesk-relay (mode internet), jadi keduanya selalu menyajikan viewer yang sama.
package web

import _ "embed"

//go:embed index.html
var Index []byte
