package reality

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/bubble"
)

// blackholed is a dial whose first n attempts get no answer: they block
// until their context ends, as a connect whose SYNs are dropped does.
func blackholed(n int64, calls *atomic.Int64) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, _, _ string) (net.Conn, error) {
		if calls.Add(1) <= n {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		a, b := net.Pipe()
		_ = b.Close()
		return a, nil
	}
}

func inBubble(f func(t *testing.T)) func(t *testing.T) {
	return func(t *testing.T) { synctest.Test(t, f) }
}

// TestConnectRetriesABlackholedSYNOnAFreshSocket: attempts that get no
// answer within the attempt's bound give way to a fresh one, until one
// connects; a refusal ends the dial at once, and so does the dial's own
// deadline.
func TestConnectRetriesABlackholedSYNOnAFreshSocket(t *testing.T) {
	const attempt = 50 * time.Millisecond
	t.Run("blackholed twice", inBubble(func(t *testing.T) {
		var calls atomic.Int64
		start := time.Now()
		c, err := connect(context.Background(), blackholed(2, &calls), "192.0.2.1:443", attempt)
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		_ = c.Close()
		if n, took := calls.Load(), time.Since(start); n != 3 || took != 2*attempt {
			t.Fatalf("%d attempts in %v, want 3 in %v", n, took, 2*attempt)
		}
	}))
	t.Run("refused", func(t *testing.T) {
		var calls atomic.Int64
		refused := func(context.Context, string, string) (net.Conn, error) {
			calls.Add(1)
			return nil, syscall.ECONNREFUSED
		}
		if _, err := connect(context.Background(), refused, "192.0.2.1:443", attempt); !errors.Is(err, syscall.ECONNREFUSED) || calls.Load() != 1 {
			t.Fatalf("%d attempts ending in %v, want 1 refused", calls.Load(), err)
		}
	})
	t.Run("deadline", inBubble(func(t *testing.T) {
		var calls atomic.Int64
		ctx, cancel := context.WithTimeout(context.Background(), 5*attempt/2)
		defer cancel()
		if _, err := connect(ctx, blackholed(100, &calls), "192.0.2.1:443", attempt); err == nil || calls.Load() != 3 {
			t.Fatalf("%d attempts ending in %v, want 3 and the deadline's error", calls.Load(), err)
		}
	}))
}

// TestADialsConnectsAreBoundByTheConnectTimeout: a connect that outlasts
// Options.ConnectTimeout gives way to a fresh socket; by default a
// connect has DefaultConnectTimeout.
func TestADialsConnectsAreBoundByTheConnectTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		if got := New(Options{}).ConnectTimeout(); got != DefaultConnectTimeout {
			t.Fatalf("default connect timeout %v, want %v", got, DefaultConnectTimeout)
		}
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = ln.Close() }()
		var calls atomic.Int64
		// The first socket stalls past the bound before it connects, as an
		// unanswered SYN would.
		stall := func(string, string, syscall.RawConn) error {
			if calls.Add(1) == 1 {
				bubble.Sleep(150 * time.Millisecond)
			}
			return nil
		}
		tr := New(Options{ConnectTimeout: 50 * time.Millisecond, Control: stall})
		c, err := tr.dialTCP(context.Background(), ln.Addr().String())
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		_ = c.Close()
		if n := calls.Load(); n != 2 {
			t.Fatalf("%d sockets, want 2: the stalled one, then a fresh one", n)
		}
	})
}
