package dns

import (
	"errors"

	"golang.org/x/sys/windows"
)

// Windows fails the read of a datagram too big for the buffer where other
// systems truncate it quietly.
func isMessageSize(err error) bool { return errors.Is(err, windows.WSAEMSGSIZE) }
