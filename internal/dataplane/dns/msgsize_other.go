//go:build !windows

package dns

// Here the read truncates a datagram too big for the buffer instead of
// failing, and the size check catches it.
func isMessageSize(error) bool { return false }
