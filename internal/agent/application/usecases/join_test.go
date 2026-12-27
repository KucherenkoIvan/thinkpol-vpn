package usecases_test

import (
	"context"
	"testing"
	"testing/synctest"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/usecases"
)

// A service that the system stops as the member quits has quit: it stays down.
func TestQuitAsTheSystemStopsIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := &usecases.JoinCommands{}
		if err := c.Resume(nil); err != nil {
			t.Fatal(err)
		}
		quit := make(chan error, 1)
		go func() { quit <- c.Quit(t.Context()) }()
		synctest.Wait()
		ctx, stop := context.WithCancel(t.Context())
		stop()
		if joined, quit := c.Run(ctx); joined || !quit {
			t.Errorf("joined %v, quit %v", joined, quit)
		}
		if err := <-quit; err != nil {
			t.Error(err)
		}
	})
}
