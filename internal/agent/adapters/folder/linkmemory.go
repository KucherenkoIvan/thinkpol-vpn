package folder

import (
	"errors"
	"io/fs"
	"log/slog"
)

const p2pFileLimit = 64 << 10

// LinkMemory is a p2p.Memory. Without it the node only takes longer to find its
// peers, so nothing fails with it.
type LinkMemory struct {
	Folder Folder
	Log    *slog.Logger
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
		err = d.Write(P2PFile, b)
		_ = d.Close()
	}
	if err != nil {
		m.Log.Warn("how p2p links are reached isn't kept for the next start", "err", err)
	}
}
