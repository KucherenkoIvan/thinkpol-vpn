package netcfg

import "testing"

// The tally counts each kind on its own, and nothing for eventNone.
func TestWatchTallyCountsByKind(t *testing.T) {
	var tally watchTally
	for _, e := range []watchEvent{
		eventLink, eventLink, eventAddress, eventRoute, eventRoute, eventRoute,
		eventOwnRoute, eventOwnRoute, eventOwnRoute, eventOwnRoute, eventRule, eventLost, eventNone,
	} {
		tally.add(e)
	}
	want := WatchEvents{Links: 2, Addresses: 1, Routes: 3, OwnRoutes: 4, Rules: 1, Lost: 1}
	if got := tally.events(); got != want {
		t.Errorf("tally %+v, want %+v", got, want)
	}
}
