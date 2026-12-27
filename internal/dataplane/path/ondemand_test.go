package path_test

import (
	"testing"
	"testing/synctest"
	"time"

	"golang.zx2c4.com/wireguard/conn"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/memory"
)

const quietAfter = 3 * time.Minute // path's

// pairOnDemand: A and B reach each other by a link A dials on demand and, after
// it, through S.
type pairOnDemand struct {
	*fabric
	a, b     *rawBind
	toA, toB conn.Endpoint
}

func newPairOnDemand(t *testing.T, f *fabric) *pairOnDemand {
	f.add("A", "B", "S")
	f.dial("A", "S")
	f.dial("B", "S")
	f.route("S", "A", "A")
	f.route("S", "B", "B")
	secret := f.accept("B", "A", transport.SpaceID{})
	n := f.node("A")
	n.table.Links = append(n.table.Links, path.Link{Node: id("B"), OnDemand: true, Endpoints: []path.Endpoint{{
		Transport: memory.Name, Dialer: silenceable{f: f, from: "A", to: "B"}, Address: "B",
		Config: transport.DialConfig{Credential: secret},
	}}})
	n.Update(n.table)
	p := &pairOnDemand{fabric: f, a: f.bind("A", peer("B", "B", "S")), b: f.bind("B", peer("A", "A", "S"))}
	p.toA, p.toB = p.b.endpoint(t, "A"), p.a.endpoint(t, "B")
	return p
}

func (p *pairOnDemand) linked() bool { return p.isUp("A", "B") && p.isUp("B", "A") }

// Two nodes with nothing to say have no link, whatever WireGuard says of its own;
// what either sends first goes through the relay at once and brings the link up,
// and the link ends when both are quiet.
func TestALinkOnDemandIsThereWhileThereIsTraffic(t *testing.T) {
	for _, first := range []string{"A", "B"} {
		t.Run(first+" speaks first", func(t *testing.T) {
			eachSemantics(t, func(t *testing.T, f *fabric) {
				p := newPairOnDemand(t, f)
				from, to, ep := p.a, p.b, p.toB
				if first == "B" {
					from, to, ep = p.b, p.a, p.toA
				}
				for round := range 2 {
					keepalive := make([]byte, 32)
					keepalive[0] = 4
					during(10*time.Minute, func() {
						if time.Now().Second() == 0 {
							from.sendWG(t, ep, keepalive)
							to.await(t, string(keepalive))
						}
					})
					if n := len(f.dials("A", "B")); n != round || p.linked() {
						t.Fatalf("nothing to say: %d links dialed (up: %v), want %d", n, p.linked(), round)
					}

					from.send(t, ep, "hello")
					synctest.Wait()
					to.expect(t, "hello") // no time passed: it didn't wait for the link
					f.until("the link is up", p.linked)

					during(2*quietAfter, func() {
						if time.Now().Second()%50 == 0 {
							from.send(t, ep, "more")
							to.send(t, to.expect(t, "more").ep, "answer")
							ep = from.expect(t, "answer").ep // as WireGuard does
						}
					})
					if n := len(f.dials("A", "B")); n != round+1 || !p.linked() {
						t.Fatalf("under traffic: %d links dialed (up: %v), want %d and up", n, p.linked(), round+1)
					}
					if a, b := p.a.current("B"), p.b.current("A"); a != "B" || b != "A" {
						t.Fatalf("the traffic goes through %s and %s, want the link", a, b)
					}
				}
			})
		})
	}
}

// With no way to the far end the dials go on only while there is traffic.
func TestALinkOnDemandThatFailsIsLeftAlone(t *testing.T) {
	eachSemantics(t, func(t *testing.T, f *fabric) {
		p := newPairOnDemand(t, f)
		f.silence("A", "B", true)
		p.a.send(t, p.toB, "hello")
		p.b.await(t, "hello")
		during(quietAfter+time.Minute, func() {})
		dials := len(f.dials("A", "B"))
		if dials < 2 {
			t.Fatalf("%d dials under traffic, want more", dials)
		}
		during(10*time.Minute, func() {})
		if n := len(f.dials("A", "B")); n != dials {
			t.Fatalf("%d dials more with nothing to say", n-dials)
		}
	})
}
