package agent

import (
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/folder"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/trusteddir"
)

// ConnectRecord keeps a device's connect choice for the boot it was made in,
// under the service (Config.Service). A later start in the same boot (a crash
// and the service manager's restart) follows it, so it neither drops a
// connected member nor undoes their disconnect or rollback. It is read and
// written under the host lock.
type ConnectRecord interface {
	// Load's ok is false when this boot has no record.
	Load() (connect, ok bool, err error)
	Save(connect bool) error
}

func HostConnectRecord() ConnectRecord {
	return folder.ConnectRecord{Dir: HostLockDir(), Boot: trusteddir.BootSession}
}
