package service

import (
	"context"
	"time"
)

// Windows' service controls. controlStopForGood is ours, from the range Windows
// leaves to services.
const (
	controlStop        = 1
	controlShutdown    = 5
	controlStopForGood = 128
)

// supervise runs the agent until it ends, or until limit after a control asked it
// to stop. again: Windows is to start the agent again, unless the member quit (0;
// ExitStopped). Only a shutdown and install's,
// update's and uninstall's own stop are meant to last: any other also comes from
// Windows itself, which stops the services that depend on one it stops.
func supervise(controls <-chan uint32, stopping func(), limit time.Duration, agent func(context.Context) int) (code int, again bool) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ended := make(chan int, 1)
	go func() { ended <- agent(ctx) }()
	again = true
	var late <-chan time.Time
	for {
		select {
		case code := <-ended:
			return code, again && code != 0
		case <-late:
			return 1, again
		case c := <-controls:
			if c != controlStop && c != controlShutdown && c != controlStopForGood {
				continue
			}
			again = again && c == controlStop
			if late == nil {
				late = time.After(limit)
				stopping()
				cancel()
			}
		}
	}
}
