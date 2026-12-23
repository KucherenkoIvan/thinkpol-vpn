//go:build windows && wintun_embed

package tun

import _ "embed"

//go:embed wintun.dll
var wintunDLL []byte
