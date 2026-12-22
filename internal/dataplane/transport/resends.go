package transport

// Resends are kernel counts of bytes a stream link's outer connection sent,
// retransmissions included (on macOS assumed: TCPResends), and retransmitted.
type Resends struct {
	Sent, Resent uint64
}

// ResendReader is a Link whose outer connection's send counters the OS gives.
//
// The path layer redials such a link make before break when it keeps resending, so
// the transport's listener must keep a credential's two newest links: the redial's
// must not supersede the old link before the traffic moved.
type ResendReader interface {
	// Resends is false where the OS gives no counters, or the link is closed.
	Resends() (Resends, bool)
}
