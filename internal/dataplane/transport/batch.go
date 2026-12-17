package transport

// BatchWriter is a Link whose transport can write frames its caller
// already has queued as units of its own making, a TLS record for reality
// (docs/design/transports.md "Writing what is already queued"). The unit,
// its size and its padding are the transport's; the caller learns none of
// them.
type BatchWriter interface {
	// Batching reports whether the transport's own options turn batching
	// on for the link. It doesn't change over the link's life. A caller
	// uses WriteFrame only where it is true.
	Batching() bool
	// WriteFrame takes one packet, as WritePacket does, and doesn't
	// retain f. While more, the caller has another frame ready and calls
	// again at once, so the transport may hold what doesn't fill a unit;
	// without more it writes everything it holds. An empty f with more
	// false is the end mark: what is held is written, ending the unit
	// there. WritePacket too writes what is held first.
	//
	// held is how many of the frames taken, the newest ones, aren't
	// wholly written yet, and capped whether this call wrote a unit that
	// reached the transport's cap. An error matching net.ErrClosed is
	// final: what was held is lost, and the frames the call wrote before
	// it failed are not reported. Any other is f's alone: f wasn't taken,
	// and what was held goes on, or out, as if the call had brought no
	// frame.
	WriteFrame(f []byte, more bool) (held int, capped bool, err error)
}
