package agent

import (
	"errors"
	"io/fs"
	"log/slog"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/p2p"
)

const p2pFileLimit = 64 << 10

// p2pMemory keeps P2PFile. Without it the node only takes longer to find its
// peers, so nothing fails with it.
type p2pMemory struct {
	dir string
	log *slog.Logger
}

func (n *Node) p2pMemory() p2p.Memory { return p2pMemory{n.cfg.spaceDir(), n.logs.Logger} }

func (m p2pMemory) Load() []byte {
	var b []byte
	d, err := openPrivateDir(m.dir)
	if err == nil {
		b, _, err = d.read(P2PFile, p2pFileLimit)
		_ = d.Close()
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		m.log.Warn("how p2p links were last reached is unknown", "err", err)
	}
	return b
}

func (m p2pMemory) Save(b []byte) {
	d, err := openPrivateDir(m.dir)
	if err == nil {
		err = d.write(P2PFile, b)
		_ = d.Close()
	}
	if err != nil {
		m.log.Warn("how p2p links are reached isn't kept for the next start", "err", err)
	}
}
