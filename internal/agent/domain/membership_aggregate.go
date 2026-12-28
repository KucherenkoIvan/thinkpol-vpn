package domain

import (
	"errors"
	"fmt"

	"github.com/KucherenkoIvan/go-kernel/ddd"

	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// Rejected is a part of the map that the node's config.json doesn't allow, or that the
// node can't use. What names no public address.
type Rejected struct {
	What string
	Why  Reason
}

type Reason string

const (
	TransportNotAllowed Reason = "transport_not_allowed"
	SwitchNotAllowed    Reason = "switch_not_allowed"
	DefaultNotUsable    Reason = "default_not_usable"
	// ListenerLinuxOnly: a member's machine has a public port on Linux alone.
	ListenerLinuxOnly Reason = "listener_linux_only"
)

// Narrow cuts a section to what the node's config.json allows.
type Narrow func(netmap.Section) (netmap.Section, []Rejected)

// Membership is what the newest map of a space makes of one node. Every node takes its
// maps through one, so what a map means is the same however it runs.
type Membership struct {
	ddd.EventRecorder[Event]
	node      netmap.NodeID
	key       netmap.NodePrivateKey
	closedOff bool
	narrow    Narrow

	current  *netmap.Map
	section  netmap.Section
	rejected []Rejected
	removed  bool
	mismatch bool
	// hostTaken: some map so far had the node touch its machine's network.
	hostTaken bool
}

// NewMembership begins with m, verified. A map without a section for the node is no
// error: Removed says it.
func NewMembership(m *netmap.Map, key netmap.NodePrivateKey, node netmap.NodeID, closedOff bool, narrow Narrow) (*Membership, error) {
	s := &Membership{node: node, key: key, closedOff: closedOff, narrow: narrow}
	section, err := sectionIfIn(m, key, node)
	if err != nil {
		return s, err
	}
	s.take(m, section)
	return s, nil
}

// OpenMap is a map somebody hands over, checked against the space's keys, and the section
// for the node in it. Its errors are [OpenSection]'s and netmap.Verify's.
func OpenMap(envelope []byte, trust netmap.Trust, key netmap.NodePrivateKey, node netmap.NodeID) (*netmap.Map, netmap.Section, error) {
	m, err := netmap.Verify(envelope, trust)
	if err != nil {
		return nil, netmap.Section{}, err
	}
	s, err := OpenSection(m, key, node)
	return m, s, err
}

// OpenSection is netmap.ErrNotRecipient for a node that isn't in the space.
func OpenSection(m *netmap.Map, key netmap.NodePrivateKey, node netmap.NodeID) (netmap.Section, error) {
	s, err := m.Open(key)
	if err != nil {
		return netmap.Section{}, fmt.Errorf("map version %d: %w", m.Header().Version, err)
	}
	if s.Node.ID != node {
		return netmap.Section{}, fmt.Errorf("map version %d: the section for this node's key is node %s's, the key file says %s: %w", m.Header().Version, s.Node.ID, node,
			&OtherNodesSectionError{Section: s.Node.ID.String(), Node: node.String()})
	}
	return s, nil
}

// Fits is whether a node that runs closed off, or doesn't, does what s asks of it
// (PRD A4). Ask before narrowing: a map that asks a member's machine to serve is a
// mistake to say, not one to run the rest of.
func Fits(closedOff bool, s netmap.Section) bool {
	if closedOff {
		return !s.Node.LANOrTunnel()
	}
	return !s.Node.Egress && (s.Node.LANOrTunnel() || !s.Node.Relay && len(s.Node.Listeners) == 0)
}

// TakeMap takes a newer map of the space. Its error leaves the current one:
// ErrMapNotNewer for one merely not newer.
func (s *Membership) TakeMap(envelope []byte) error {
	m, section, err := NextMap(s.current, envelope, s.key, s.node)
	if err != nil {
		return err
	}
	s.take(m, section)
	return nil
}

// NextMap is the map after current, and the node's section in it: nil in a map without
// the node, which is taken all the same, so no older one that has it can come back. An
// error comes with the map if it is one of the space.
func NextMap(current *netmap.Map, envelope []byte, key netmap.NodePrivateKey, node netmap.NodeID) (*netmap.Map, *netmap.Section, error) {
	m, err := current.Next(envelope)
	if errors.Is(err, netmap.ErrNotNewer) {
		return nil, nil, ErrMapNotNewer
	}
	if err != nil {
		return nil, nil, err
	}
	s, err := sectionIfIn(m, key, node)
	return m, s, err
}

func sectionIfIn(m *netmap.Map, key netmap.NodePrivateKey, node netmap.NodeID) (*netmap.Section, error) {
	s, err := OpenSection(m, key, node)
	if errors.Is(err, netmap.ErrNotRecipient) {
		return nil, nil
	}
	return &s, err
}

func (s *Membership) take(m *netmap.Map, section *netmap.Section) {
	if section == nil {
		// It keeps its last section.
		s.current, s.mismatch, s.hostTaken = m, false, true
		if !s.removed {
			s.removed = true
			s.PushEvent(RemovedFromSpace)
		}
		return
	}
	if s.removed {
		s.PushEvent(BackInSpace)
	}
	mismatch := !Fits(s.closedOff, *section)
	switch {
	case mismatch && !s.mismatch:
		s.PushEvent(MismatchBegan)
	case !mismatch && s.mismatch:
		s.PushEvent(MismatchEnded)
	}
	s.current, s.removed, s.mismatch, s.hostTaken = m, false, mismatch, s.hostTaken || !mismatch
	last := s.section.Node.Defaults
	s.section, s.rejected = s.narrow(*section)
	if s.closedOff {
		var left []string
		s.section.Node.Defaults, left = s.section.Node.Defaults.WithoutMember()
		for _, key := range left {
			s.rejected = append(s.rejected, Rejected{What: key, Why: DefaultNotUsable})
		}
	}
	if mismatch {
		s.section.Node.Defaults = last // as for a removed node: neither opens the kill switch on the way
	}
	if len(s.Rejected()) > 0 {
		s.PushEvent(PartsRejected)
	}
}

func (s *Membership) Map() *netmap.Map { return s.current }

func (s *Membership) ClosedOff() bool { return s.closedOff }

// Asked refuses what a member asks of a node that runs closed off, and of a machine that is
// in no space: it has no Membership.
func (s *Membership) Asked() error {
	switch {
	case s == nil:
		return ErrNoSpace
	case s.closedOff:
		return ErrClosedOff
	}
	return nil
}

// AskedToJoin refuses all but a machine that is in no space.
func (s *Membership) AskedToJoin() error {
	if s == nil {
		return nil
	}
	if err := s.Asked(); err != nil {
		return err
	}
	return ErrAlreadyInSpace
}

// Section is the last one the node had, narrowed; with a mismatch, its defaults are those
// of the last that had none.
func (s *Membership) Section() netmap.Section { return s.section }

// InUse is the section while the node runs it, else empty.
func (s *Membership) InUse() netmap.Section {
	if s.Out() {
		return netmap.Section{}
	}
	return s.section
}

func (s *Membership) Removed() bool { return s.removed }

// Mismatch: the section isn't one this node runs (Fits).
func (s *Membership) Mismatch() bool { return s.mismatch }

// Out is whether the node runs nothing of the map.
func (s *Membership) Out() bool { return s.removed || s.mismatch }

// Rejected is empty while the node runs nothing of the map anyway.
func (s *Membership) Rejected() []Rejected {
	if s.Out() {
		return nil
	}
	return s.rejected
}

// KeepsHostAsFound is whether the node leaves its machine's network as it found it, a crashed
// run's kill switch included: a member's machine started on a map that asks it to
// serve, until another map says otherwise.
func (s *Membership) KeepsHostAsFound() bool { return !s.closedOff && !s.hostTaken }
