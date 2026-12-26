package agent

import (
	"errors"
	"log/slog"

	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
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

	// allowed narrows each section taken, and leftOut is what it cut from
	// section.
	allowed Allowed
	leftOut []LeftOut

	// mismatch is set while the section held isn't one mode runs
	// (modeMismatch): the node runs nothing of the map, as while removed.
	mode     Mode
	mismatch bool
}

const (
	modeMismatchMsg = `the map makes this node a server, but it runs in device mode, which runs no server: ` +
		`it carries nothing and leaves the host's network alone; set "mode": "server" in config.json and restart`
	serverMismatchMsg = `the map makes this node a device, but it runs in server mode, which runs no device: ` +
		`it carries nothing; set "mode": "tunnel" or "network" in config.json and restart`
)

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
	back = f.removed
	f.cur, f.removed = m, false
	f.section, f.leftOut = f.allowed.narrow(section)
	f.check()
	return true, false, back
}

// out is whether the node runs nothing of the map.
func (f *mapFollower) out() bool { return f.removed || f.mismatch }

// inUse is the section while the node runs it, else empty.
func (f *mapFollower) inUse() netmap.Section {
	if f.out() {
		return netmap.Section{}
	}
	return f.section
}

// check compares the section with the node's mode, and says what isn't run of it.
func (f *mapFollower) check() {
	was, version := f.mismatch, f.cur.Header().Version
	f.mismatch = modeMismatch(f.mode, f.section.Node.Kind)
	switch {
	case f.mismatch && !was && f.mode == ModeServer:
		f.log.Error(serverMismatchMsg, "version", version)
	case f.mismatch && !was:
		f.log.Error(modeMismatchMsg, "version", version)
	case was && !f.mismatch:
		f.log.Info("the map fits this node's mode again", "version", version, "mode", f.mode)
	}
	for _, l := range f.notAllowed() {
		f.log.Warn("left out of the map: config.json doesn't allow it", "what", l.What, "problem", l.Why, "version", version)
	}
}

// notAllowed is empty while the node runs nothing of the map anyway.
func (f *mapFollower) notAllowed() []LeftOut {
	if f.out() {
		return nil
	}
	return f.leftOut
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
