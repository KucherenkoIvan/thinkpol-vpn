package agent

import (
	"errors"
	"log/slog"

	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// mapFollower follows one space's maps for one node. A node that runs closed off, one
// that doesn't and one waiting while removed all take envelopes through one, so what a
// newer map means can't drift between them.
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

	// allowed narrows each section taken, and rejected is what it cut from
	// section.
	allowed  Allowed
	rejected []Rejected

	// mismatch is set while the section held isn't one this node runs
	// (isolationMismatch): it runs nothing of the map, as while removed.
	closedOff bool
	mismatch  bool
}

const (
	needsIsolationMsg = `the map has this node relay, let traffic out or listen, which only a node that runs closed off does: ` +
		`it carries nothing and leaves the host's network alone; put "isolation" in place of "mode" in config.json and restart`
	needsModeMsg = `the map turns on LAN or tunnel for this node, which one that runs closed off doesn't do: ` +
		`it carries nothing; put "mode": "tunnel" or "lan" in place of "isolation" in config.json and restart`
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
	was := f.mismatch
	f.mismatch = isolationMismatch(f.closedOff, section)
	f.section, f.rejected = f.allowed.narrow(section)
	f.say(was)
	return true, false, back
}

// out is whether the node runs nothing of the map.
func (f *mapFollower) out() bool { return f.removed || f.mismatch }

// say says what isn't run of the section; was is mismatch before it was taken.
func (f *mapFollower) say(was bool) {
	version := f.cur.Header().Version
	switch {
	case f.mismatch && !was && f.closedOff:
		f.log.Error(needsModeMsg, "version", version)
	case f.mismatch && !was:
		f.log.Error(needsIsolationMsg, "version", version)
	case was && !f.mismatch:
		f.log.Info("the map fits how this node runs again", "version", version)
	}
	for _, l := range f.rejectedParts() {
		f.log.Warn("rejected from the map: config.json doesn't allow it", "what", l.What, "problem", l.Why, "version", version)
	}
}

// rejectedParts is empty while the node runs nothing of the map anyway.
func (f *mapFollower) rejectedParts() []Rejected {
	if f.out() {
		return nil
	}
	return f.rejected
}

func (f *mapFollower) refused() { f.report.set(func(p *report) { p.mapsRefused++ }) }

func (f *mapFollower) sayBack() {
	f.log.Info("back in space", "version", f.cur.Header().Version)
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
