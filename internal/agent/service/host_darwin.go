package service

import "time"

const startsAt = launchdStartsAt

var startInstalled = Launchd{}.StartInstalled

func hostSystem() System { return Launchd{Poll: 500 * time.Millisecond} }
