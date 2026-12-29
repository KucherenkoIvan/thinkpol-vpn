package agent

import (
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/folder"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/trusteddir"
)

func HostConnectRecord() folder.ConnectRecord {
	return folder.ConnectRecord{Dir: HostLockDir(), Boot: trusteddir.BootSession}
}
