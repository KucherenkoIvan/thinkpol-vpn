//go:build linux && !android

package service

const startsAt = systemdStartsAt

func hostSystem() System { return Systemd{} }

var startInstalled = Systemd{}.StartInstalled
