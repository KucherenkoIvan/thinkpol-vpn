package transport

import "time"

// PathView is the path layer's estimates of a link: each is the best sample of a
// window that turns every few seconds. A zero field is not measured yet.
type PathView struct {
	// SendRate is the highest rate, in bytes per second, at which the path layer
	// wrote frames into the link in the window: under a saturating load the rate
	// the link takes, otherwise the load.
	SendRate uint64
	// CurrentRate is SendRate over the window's current half alone (up to 5 s),
	// so it follows a drop sooner. A half opens on one sample, so it errs low. On
	// an idle link it stands until the half ends, then reads 0.
	CurrentRate uint64
	// MinRTT is the shortest round trip in the window: probe to reply, or a frame
	// that expects an answer to the first ack that covers it. The minimum, since a
	// round trip under load includes the link's own queues.
	MinRTT time.Duration
}

// PathObserver is a Link that takes the path layer's view of it, about twice a
// second, from one goroutine at a time. ObservePath must not block. unsent is how
// many bytes the link's socket may now hold not yet sent (0: the kernel's own
// bound); an interval in which it changed isn't counted as the link's rate, since
// the socket took up or held back the difference. err reports, once, that the
// socket refused the bound.
type PathObserver interface {
	ObservePath(v PathView) (unsent int, err error)
}
