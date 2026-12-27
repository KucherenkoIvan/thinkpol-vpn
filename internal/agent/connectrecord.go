package agent

import (
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/folder"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/ports"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/trusteddir"
)

func HostConnectRecord() ports.ConnectRecord {
	return folder.ConnectRecord{Dir: HostLockDir(), Boot: trusteddir.BootSession}
}
