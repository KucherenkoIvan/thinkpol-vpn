package folder

import (
	"errors"
	"io/fs"
	"log/slog"

	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

const p2pFileLimit = 64 << 10

// LinkMemory is a p2p.Memory. Without it the node only takes longer to find its
// peers, so nothing fails with it.
type LinkMemory struct {
	Folder Folder
	// Space is whose links they are: a link that closes late mustn't leave them in the space
	// that is active by then.
	Space netmap.SpaceID
	Log   *slog.Logger
}

func (m LinkMemory) Load() []byte {
	var b []byte
	d, err := OpenPrivateDir(m.Folder.space())
	if err == nil {
		b, _, err = d.Read(P2PFile, p2pFileLimit)
		_ = d.Close()
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		m.Log.Warn("how p2p links were last reached is unknown", "err", err)
	}
	return b
}

func (m LinkMemory) Save(b []byte) {
	d, err := OpenPrivateDir(m.Folder.space())
	if err == nil {
		var in netmap.Trust
		if in, err = d.trust(); err == nil && in.SpaceID == m.Space {
			err = d.Write(P2PFile, b)
		}
		_ = d.Close()
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		m.Log.Warn("how p2p links are reached isn't kept for the next start", "err", err)
	}
}
