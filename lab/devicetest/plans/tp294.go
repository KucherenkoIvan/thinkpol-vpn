package plans

import (
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab/devicetest/plan"
)

// tp294Iface is the interface the TP-294 plan skips: stf0, which every
// Mac has (a listing recorded on a Mac names it) and which carries no
// traffic, with no address and no route. Never lo0 (the kill switch
// exempts its skip), the uplink or a utun (thinkpol's own TUN is
// exempt too): the check would prove nothing, or cut the connection.
const tp294Iface = "stf0"

// tp294 records the macOS kill switch noticing a pf skip: with thinkpol
// connected and its kill switch on before the run starts (so its anchor
// and pf reference are in the baseline), `set skip on stf0` is loaded
// before the stock rules, held past the kill switch's re-apply (at most
// about 15 s), and undone. Run it as `devicetest run TP-294 -thinkpol
// PATH`: `thinkpol diag` after each step is the status (kill switch
// enforced, its error code, the health problems), so nothing is typed.
// The baseline must list no skip at all: the core's pf-skip pre-check
// refuses to load over one. No capture: stf0 has no address to send the
// self-test's marker from, and carries nothing to see.
func tp294() plan.Plan {
	listing := plan.Read("pfctl", "-s", "Interfaces", "-v")
	anchors := plan.Read("pfctl", "-a", "com.apple", "-s", "Anchors")
	wait := plan.Ask("Wait at least 20 s from the time on this line (the kill switch re-applies within about 15 s), then press Enter alone.")
	return plan.Plan{
		Ticket: "TP-294",
		Title:  "the kill switch notices a pf skip on " + tp294Iface + ", then its undo (thinkpol connected, kill switch on)",
		// The restore's settle runs 90 s with the agent running, on top of
		// two 20 s waits and a diag after each step.
		Budget: 10 * time.Minute,
		Steps: []plan.Step{
			{Name: "baseline", Ops: []plan.Op{
				listing, anchors,
				plan.IfFailed(plan.Read("ifconfig", tp294Iface), "No "+tp294Iface+" on this Mac: the run stops here, press Enter."),
				plan.Read("netstat", "-rn", "-f", "inet"),
				plan.Read("netstat", "-rn", "-f", "inet6"),
			}},
			// Its diag is taken after the wait, with the skip still on.
			{Name: "skip-on-" + tp294Iface, Ops: []plan.Op{
				plan.IfFailed(plan.Do(plan.PfSkip(tp294Iface)), tp294Iface+"'s load was refused or failed: press Enter."),
				listing, anchors, wait,
			}},
			{Name: "undone", Ops: []plan.Op{
				plan.IfFailed(plan.UndoLast(), tp294Iface+"'s undo failed: press Enter, and follow what the restore says."),
				listing, anchors, wait,
			}},
		},
	}
}
