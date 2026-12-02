package transport

// Resends is what the kernel counted of what a stream link's outer
// connection sent: bytes sent, retransmissions included (on macOS
// assumed: TCPResends), and the bytes retransmitted. Their ratio is the connection's resent share, which the
// path layer judges a link's loss by.
type Resends struct {
	Sent, Resent uint64
}

// ResendReader is a Link whose outer connection's send counters the OS
// gives (TCPResends). Datagram links have none: nothing is retransmitted
// under them.
//
// The path layer redials such a link make before break when it keeps
// resending, so a transport whose links are ResendReaders must have its
// listener keep a credential's two newest links: the redial's must not
// supersede the link it is to replace before the traffic moved
// (transporttest's Harness.KeepsTwo).
type ResendReader interface {
	// Resends reads the counters; false where the OS gives none, or
	// the link is closed.
	Resends() (Resends, bool)
}
