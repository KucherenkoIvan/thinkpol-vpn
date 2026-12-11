package plans

import (
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab/devicetest/plan"
)

// tp143 records how pf lists a skipped interface: pf's listings on a
// stock Mac, then with `set skip on lo0` loaded before the stock rules,
// then after its undo. No capture: nothing here is on the wire.
//
// A device run on macOS 26, 2026-11-29 answered the ticket's question:
// pfctl lists a skip on lo0 as "lo0 (skip)" in `-s Interfaces -v` and
// `-vv`, even with pf disabled, and a skip on lo, the group's name, marks
// no interface. The plan's former skip on lo is gone: the core can't show
// an unlisted skip undone, so its undo failed and the run ended LEFT until
// a reboot.
func tp143() plan.Plan {
	listings := []plan.Op{
		plan.Read("pfctl", "-s", "Interfaces", "-v"),
		plan.Read("pfctl", "-s", "Interfaces", "-vv"),
		plan.Read("pfctl", "-s", "info", "-v"),
	}
	skip := append([]plan.Op{plan.IfFailed(plan.Do(plan.PfSkip("lo0")), "lo0's load was refused or failed: press Enter.")}, listings...)
	skip = append(skip,
		plan.IfFailed(plan.UndoLast(), "lo0's undo failed: press Enter, and follow what the restore says."),
		plan.Read("pfctl", "-s", "Interfaces", "-v"))
	return plan.Plan{
		Ticket: "TP-143",
		Title:  "how pf lists a skipped interface: pf's listings on a stock Mac, with a skip on lo0, then undone",
		Budget: 5 * time.Minute,
		Steps:  []plan.Step{{Name: "stock", Ops: listings}, {Name: "skip-on-lo0", Ops: skip}},
	}
}
