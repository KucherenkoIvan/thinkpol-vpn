package agent

import (
	"errors"
	"log/slog"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/netmap"
)

// mapFollower follows one space's maps for one node. Device mode, server mode and a
// node waiting while removed all take envelopes through one, so what a newer map
// means can't drift between them.
type mapFollower struct {
	log  *slog.Logger
	keys NodeKeys
	// report counts the maps refused, never one merely not newer; nil counts
	// nowhere.
	report *report

	cur     *netmap.Map
	section netmap.Section
	removed bool

	// removedMsg completes the removal warning with what stopping means here.
	removedMsg string

	// device is a follower in device mode, which never runs a server's
	// section (PRD A4): mismatch is set while the section held is one,
	// and the node runs nothing of the map, as while removed.
	device   bool
	mismatch bool
}

const modeMismatchMsg = `the map makes this node a server, but it runs in device mode, which runs no server: ` +
	`it carries nothing and leaves the host's network alone; set "mode": "server" in config.json and restart`

// take takes a newer map. removed is only for the map that removes the node, not
// when it was out already; back when the node returns after a removal: the caller
// says so (sayBack) once it knows what the node is back as. A map without a
// section for the node keeps its last section.
func (f *mapFollower) take(envelope []byte) (taken, removed, back bool) {
	m, err := f.cur.Next(envelope)
	if errors.Is(err, netmap.ErrNotNewer) {
		f.log.Debug("map not newer, ignored", "version", f.cur.Header().Version)
		return false, false, false
	}
	if err != nil {
		f.log.Warn("map refused, keeping the current one", "version", f.cur.Header().Version, "err", err)
		f.refused()
		return false, false, false
	}
	section, err := openSection(m, f.keys)
	if errors.Is(err, netmap.ErrNotRecipient) {
		// The map is taken, so no older one that has the node can come back.
		return true, f.markRemoved(m), false
	}
	if err != nil {
		f.log.Error("map refused, keeping the current one", "version", f.cur.Header().Version, "err", err)
		f.refused()
		return false, false, false
	}
	// Kind 0 is no kind held yet: a follower that starts while the node is out
	// of its space. A device's mismatch says what a change means there.
	if !f.device && f.section.Node.Kind != 0 && section.Node.Kind != f.section.Node.Kind {
		f.log.Warn("the map changes this node's kind; the node's mode is its own (config.json) and doesn't follow it", "kind", section.Node.Kind)
	}
	back = f.removed
	f.cur, f.section, f.removed = m, section, false
	f.checkKind()
	return true, false, back
}

// out is whether the node runs nothing of the map.
func (f *mapFollower) out() bool { return f.removed || f.mismatch }

func (f *mapFollower) checkKind() {
	was := f.mismatch
	f.mismatch = f.device && f.section.Node.Kind == netmap.NodeServer
	switch {
	case f.mismatch && !was:
		f.log.Error(modeMismatchMsg, "version", f.cur.Header().Version)
	case was && !f.mismatch:
		f.log.Info("the map makes this node a device again", "version", f.cur.Header().Version)
	}
}

func (f *mapFollower) refused() { f.report.set(func(p *report) { p.mapsRefused++ }) }

func (f *mapFollower) sayBack(attrs ...any) {
	f.log.Info("back in space", append([]any{"version", f.cur.Header().Version}, attrs...)...)
}

// markRemoved warns once per removal; now is whether m is what removed the node.
func (f *mapFollower) markRemoved(m *netmap.Map) (now bool) {
	f.cur = m
	if f.removed {
		return false
	}
	f.removed, f.mismatch = true, false
	f.log.Warn("removed from space: the map has no section for this node; "+f.removedMsg,
		"version", m.Header().Version)
	return true
}
