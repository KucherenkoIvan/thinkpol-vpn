package transport

// Resends are kernel counts of bytes a stream link's outer connection sent,
// retransmissions included (on macOS assumed: TCPResends), and retransmitted.
type Resends struct {
	Sent, Resent uint64
}
