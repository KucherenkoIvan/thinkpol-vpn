package gate

import (
	"crypto/ecdh"
	"crypto/rand"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/reality"
	transportv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/transport/v1"
)

// While a reality listener's site fails its check, the gate checks it again only once
// reality's own wait has passed (half of 10 s to all of it, doubling to at most 2 min),
// 7 s later at most, and the gaps between checks keep to no period: for none from 100 ms
// to 10 s, in steps of 10 ms, is every gap within 10 ms of a multiple (RESIDUAL-RISKS.md
// RR66). Random waits do so by chance with odds under 1e-13.
func TestASitesChecksKeepToNoPeriod(t *testing.T) {
	site, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = site.Close() }()
	var dials atomic.Int64
	go func() { // outside the bubble, whose clock a wait for the network would stop
		for {
			c, err := site.Accept()
			if err != nil {
				return
			}
			dials.Add(1)
			_ = c.Close()
		}
	}()
	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	settings, err := proto.Marshal(&transportv1.RealityListenSettings{PrivateKey: key.Bytes(), Target: site.Addr().String(), ServerNames: []string{"www.example.net"}})
	if err != nil {
		t.Fatal(err)
	}
	var gaps []time.Duration
	synctest.Test(t, func(t *testing.T) {
		s := newTestShared(t, reality.New(reality.Options{}))
		var last time.Time
		var seen int64
		s.keepTrying(Listener{ID: 1, Transport: reality.Name, Settings: settings}, Socket{Listen: func() (net.Listener, error) { return nil, errors.New("not reached") }}, func(h Heard) error {
			if h.Err == "" {
				t.Error("it serves")
			}
			if n := dials.Load(); n != seen {
				if seen > 0 {
					gaps = append(gaps, time.Since(last))
				}
				seen, last = n, time.Now()
			}
			if len(gaps) == 24 {
				return errors.New("enough")
			}
			return nil
		})
	})
	t.Log(gaps)
	top := 10 * time.Second
	for i, gap := range gaps {
		if gap < top/2 || gap > top+7*time.Second {
			t.Errorf("gap %d is %v, want %v to %v", i, gap, top/2, top+7*time.Second)
		}
		top = min(2*top, 2*time.Minute)
	}
	const tolerance = 10 * time.Millisecond
	for p := 100 * time.Millisecond; p <= 10*time.Second; p += 10 * time.Millisecond {
		onGrid := true
		for _, gap := range gaps {
			off := gap % p
			onGrid = onGrid && (off <= tolerance || p-off <= tolerance)
		}
		if onGrid {
			t.Fatalf("every gap is within %v of a multiple of %v", tolerance, p)
		}
	}
}
