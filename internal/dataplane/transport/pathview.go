package transport

import "time"

// PathView is what the path layer estimated of one of its links over the
// last few seconds, handed to the link's transport (PathObserver). The
// fields are windowed estimates, not counters: each is the best sample of
// a window that turns every few seconds. It is read-only, and what the
// numbers mean is the transport's to decide. A zero field is not measured
// yet.
type PathView struct {
	// SendRate is the highest rate, in bytes per second, at which the
	// path layer wrote frames into the link in any of its sample
	// intervals in the window: the rate written, which under a saturating
	// load is the rate the link takes, and otherwise the load.
	SendRate uint64
	// CurrentRate is SendRate over the window's current half alone (up to
	// 5 s): after the rate drops it follows within a half window, where
	// SendRate takes a whole one. A half opens on one sample, so it errs
	// low. On a link gone idle it stands until the half ends, then reads
	// 0, as before the first sample.
	CurrentRate uint64
	// MinRTT is the shortest round trip the path layer measured on the
	// link in the window: from a probe to its reply, and from a frame
	// that expects an answer to the first ack that covers it, if that
	// came within the link's answer window. It is the minimum, not the
	// smoothed value: a round trip measured under load includes the
	// link's own queues.
	MinRTT time.Duration
}

// PathObserver is a Link that takes the path layer's view of it, about
// twice a second while the link is open, from one goroutine at a time.
// ObservePath must not block. It returns how many bytes the link's socket
// may now hold not yet sent (0: the kernel's own bound): the path layer
// reports it in the link's status, and doesn't count the writes of an
// interval in which it changed as the link's rate, since the socket took
// up or held back the difference. err reports, once, that the socket
// refused the bound the transport wanted; the path layer counts and logs
// it.
type PathObserver interface {
	ObservePath(v PathView) (unsent int, err error)
}
