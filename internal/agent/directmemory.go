package agent

import (
	"errors"
	"io/fs"
	"log/slog"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/direct"
)

const directFileLimit = 64 << 10

// directMemory keeps DirectFile. Without it the node only takes longer to find its
// peers, so nothing fails with it.
type directMemory struct {
	dir string
	log *slog.Logger
}

func (n *Node) directMemory() direct.Memory { return directMemory{n.cfg.spaceDir(), n.logs.Logger} }

func (m directMemory) Load() []byte {
	var b []byte
	d, err := openPrivateDir(m.dir)
	if err == nil {
		b, _, err = d.read(DirectFile, directFileLimit)
		_ = d.Close()
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		m.log.Warn("how direct links were last reached is unknown", "err", err)
	}
	return b
}

func (m directMemory) Save(b []byte) {
	d, err := openPrivateDir(m.dir)
	if err == nil {
		err = d.write(DirectFile, b)
		_ = d.Close()
	}
	if err != nil {
		m.log.Warn("how direct links are reached isn't kept for the next start", "err", err)
	}
}
