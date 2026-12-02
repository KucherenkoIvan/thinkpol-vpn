package transport

import "time"

// PathView is what the path layer measured of one of its links, handed to
// the link's transport (PathObserver). It is read-only, and what the
// numbers mean is the transport's to decide. A zero field is not measured
// yet.
type PathView struct {
	// SendRate is the highest rate, in bytes per second, at which the
	// path layer wrote frames to the link in any of its sample intervals
	// over the last few seconds. Under a saturating load that is the rate
	// the link delivers; otherwise it is the load.
	SendRate uint64
	// MinRTT is the shortest round trip the path layer measured on the
	// link over the same window, from a frame written to the first ack
	// that covers it, and from its probes. It is the minimum, not the
	// smoothed value: a round trip measured under load includes the
	// link's own queues.
	MinRTT time.Duration
}

// PathObserver is a Link that takes the path layer's view of it, about
// twice a second while the link is open, from one goroutine at a time.
// ObservePath must not block.
type PathObserver interface {
	ObservePath(v PathView)
}
