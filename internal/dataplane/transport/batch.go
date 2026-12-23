package transport

// BatchWriter is a Link that can write frames its caller already has queued as
// units of its own making: a TLS record for reality (docs/design/transports.md
// "Writing what is already queued"), one call's datagrams for udp. The caller never
// learns the unit's size.
type BatchWriter interface {
	// Batching doesn't change over the link's life. WriteFrame may be used only
	// where it is true.
	Batching() bool
	// WriteFrame takes one packet and doesn't retain f. With more, the caller has
	// another frame ready and calls again at once, so the transport may hold what
	// doesn't fill a unit; without, it writes everything it holds. An empty f
	// without more ends the unit there. WritePacket too writes what is held first.
	//
	// held is how many of the newest frames taken aren't wholly written yet; capped
	// is whether this call wrote a unit that reached the transport's cap. An error
	// matching net.ErrClosed is final: what was held is lost, and the frames the
	// call wrote before it failed are not reported. Any other is f's alone: f wasn't
	// taken, and what was held goes on as if the call had brought no frame.
	WriteFrame(f []byte, more bool) (held int, capped bool, err error)
}
