package agent

import "errors"

var ErrAnotherAgent = errors.New("another thinkpol agent is running on this host")
