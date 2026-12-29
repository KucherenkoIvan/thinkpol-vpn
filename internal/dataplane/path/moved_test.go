package path_test

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/memory"
)

const atOnce = 200 * time.Millisecond // less than any wait before a dial

func (p *phone) silent(on bool) {
	for _, s := range servers {
		p.silence("P", s, on)
	}
}

// On another network the links are dialed anew at once: those that were up, whose far ends
// nothing of the old network tells, those whose dial can get no answer any more, and those
// that wait for their next try.
func TestAnotherNetworkIsDialedAtOnce(t *testing.T) {
	for name, before := range map[string]func(p *phone){
		"up": func(*phone) {},
		"dialing": func(p *phone) {
			p.silent(true)
			p.node("P").Moved(true)
			pass(time.Second)
		},
		"waiting": func(p *phone) {
			p.silent(true)
			p.node("P").Moved(true)
			dialed := p.dialed()
			p.until("the fourth dials", func() bool { return p.dialed() == dialed+8 })
			pass(path.DefaultDialTimeout + time.Second)
		},
	} {
		t.Run(name, func(t *testing.T) {
			eachPhone(t, func(t *testing.T, p *phone) {
				p.arrives("hello")
				before(p)
				p.silent(false)
				dialed := p.dialed()
				p.node("P").Moved(true)
				pass(atOnce)
				if n := p.dialed() - dialed; n != 2 || !p.isUp("P", "S1") || !p.isUp("P", "S2") {
					t.Fatalf("%d dials, up: %v and %v", n, p.isUp("P", "S1"), p.isUp("P", "S2"))
				}
				p.arrives("hello again")
			})
		})
	}
}

// What failed on the old network says nothing of this one: the retries start over, at the
// endpoint that was in use.
func TestAnotherNetworkIsTriedAfresh(t *testing.T) {
	eachPhone(t, func(t *testing.T, p *phone) {
		p.silent(true)
		p.p.send(t, p.toX, "hello")
		during(time.Minute, func() {})
		dialed := p.dialed()
		p.node("P").Moved(true)
		pass(path.DefaultDialTimeout + time.Second)
		if n := p.dialed() - dialed; n != 4 {
			t.Errorf("%d dials, want the second to each server soon after the first failed", n)
		}
	})
	for name, before := range map[string]func(f *fabric, hangs *atomic.Bool){
		"up": func(*fabric, *atomic.Bool) {},
		"dialing": func(f *fabric, _ *atomic.Bool) {
			f.silence("A", "B/0", true)
			f.node("A").Moved(true)
			pass(time.Second)
		},
		"hanging": func(f *fabric, hangs *atomic.Bool) { hangs.Store(true); f.node("A").Moved(true); pass(time.Second) },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newFabric(t, memory.Stream, memory.Latency(latency))
				f.add("A", "B")
				f.dialEndpoints("A", "B", "one", "other")
				var hangs atomic.Bool
				n := f.node("A")
				first := &n.table.Links[0].Endpoints[0]
				first.Dialer = hanging{first.Dialer, &hangs}
				n.Update(n.table)
				pass(time.Second)
				before(f, &hangs)
				hangs.Store(false)
				f.silence("A", "B/0", false)
				n.Moved(true)
				pass(atOnce)
				if on, links := f.on("A", "B"); on != 0 || links != 1 {
					t.Errorf("on endpoint %d, with %d links", on, links)
				}
			})
		})
	}
}

// hanging is a dialer whose dials, while hangs, end with their context alone.
type hanging struct {
	transport.Dialer
	hangs *atomic.Bool
}

func (h hanging) Dial(ctx context.Context, address string, c transport.DialConfig) (transport.Link, error) {
	if h.hangs.Load() {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return h.Dialer.Dial(ctx, address, c)
}

// Without a network nothing is dialed, whatever there is to say, and the machine may sleep.
func TestNothingIsDialedWithoutANetwork(t *testing.T) {
	eachPhone(t, func(t *testing.T, p *phone) {
		p.arrives("hello")
		rested := p.node("P").Rest(true)
		dialed := p.dialed()
		p.node("P").Moved(false)
		<-rested
		<-p.node("P").Rest(true)
		synctest.Wait()
		if n, _ := p.neighbor("P", "S1"); n.State != path.Down {
			t.Errorf("without a network: %+v", n)
		}
		during(time.Minute, func() {
			if time.Now().Nanosecond() < int(step) {
				p.p.send(t, p.toX, "is anybody there")
			}
		})
		if n := p.dialed() - dialed; n != 0 {
			t.Fatalf("%d dials", n)
		}
		p.node("P").Moved(true)
		pass(atOnce)
		if n := p.dialed() - dialed; n != 2 {
			t.Fatalf("%d dials once there is a network", n)
		}
		p.node("P").Moved(false)
		_ = p.node("P").Close()
	})
}

func TestSuspendedLinksStaySoOnAnotherNetwork(t *testing.T) {
	eachPhone(t, func(t *testing.T, p *phone) {
		p.untilSuspended()
		dialed := p.dialed()
		p.node("P").Moved(false)
		p.node("P").Moved(true)
		pass(time.Minute)
		if p.dialed() != dialed || !p.suspended() {
			t.Fatalf("%d dials, suspended: %v", p.dialed()-dialed, p.suspended())
		}
		if took := p.arrives("hello"); took > atOnce {
			t.Errorf("the next packet took %v", took)
		}
		synctest.Wait()
	})
}
