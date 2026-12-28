package path

import "slices"

// State is what a neighbor's links come to (doc.go, "The state of a neighbor").
type State uint8

const (
	Down State = iota
	Up
	Connecting
	NeverUsed
	Suspended
)

// standing is a neighbor's state, kept by what its links and its dial loop report. All of
// it is under neighbor.mu.
type standing struct {
	state State
	// without is the state while no link is up.
	without State
	// loop is what dials the neighbor, nil if nothing does. No other loop's word counts.
	loop *dialLoop
}

// settleLocked is called after whatever may have changed whether a link is up.
func (nb *neighbor) settleLocked() {
	if nb.state = nb.without; slices.ContainsFunc(nb.links, (*link).up) {
		nb.state = Up
	}
	if nb.state != Down {
		nb.downSince = 0
	} else if nb.downSince == 0 {
		nb.downSince = nb.node.now()
	}
}

func (nb *neighbor) settle() {
	nb.mu.Lock()
	defer nb.mu.Unlock()
	nb.settleLocked()
}

// dialedBy says which loop dials nb from now on, and what is known before its first report.
func (nb *neighbor) dialedBy(d *dialLoop, s State) {
	nb.mu.Lock()
	defer nb.mu.Unlock()
	nb.loop, nb.without = d, s
	nb.settleLocked()
}

// tell reports how the link is while none is up.
func (d *dialLoop) tell(s State) {
	d.nb.mu.Lock()
	defer d.nb.mu.Unlock()
	if d.nb.loop == d {
		d.nb.without = s
		d.nb.settleLocked()
	}
}

// leave has l take no more traffic, as it is being suspended; false if it was before.
func (l *link) leave() bool {
	if !l.leaving.CompareAndSwap(false, true) {
		return false
	}
	l.nb.mu.Lock()
	defer l.nb.mu.Unlock()
	if l.upSince.Load() != 0 && slices.Contains(l.nb.links, l) {
		l.nb.without = Suspended
		l.nb.settleLocked()
	}
	return true
}
