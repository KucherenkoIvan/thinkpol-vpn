package main

import (
	"testing"
	"time"
)

// TestLabKillSwitchReapply: the kill switch's timing changes only in a lab
// node, only to a shorter period of at least a second; anything else is
// the defaults.
func TestLabKillSwitchReapply(t *testing.T) {
	for _, c := range []struct {
		lab, reapply string
		want         time.Duration
	}{
		{"1", "2s", 2 * time.Second},
		{"1", "1s", time.Second},
		{"", "2s", 0},
		{"0", "2s", 0},
		{"1", "", 0},
		{"1", "two", 0},
		{"1", "500ms", 0},
		{"1", "10s", 0},
		{"1", "1h", 0},
		{"1", "855h", 0},
		{"1", "855000h", 0},  // three times it wraps negative
		{"1", "1000000h", 0}, // likewise
	} {
		env := map[string]string{"THINKPOL_LAB": c.lab, "THINKPOL_LAB_KILL_SWITCH_REAPPLY": c.reapply}
		if got := labKillSwitchReapply(func(k string) string { return env[k] }); got != c.want {
			t.Errorf("THINKPOL_LAB=%q THINKPOL_LAB_KILL_SWITCH_REAPPLY=%q: %v, want %v", c.lab, c.reapply, got, c.want)
		}
	}
	if d := platform().KillSwitchReapply; d != 0 {
		t.Errorf("outside the lab the platform's period is %v, want the default", d)
	}
}

// TestLabMTURaiseHold: the overlay MTU's raise hold changes only in a lab
// node, only to a shorter hold of at least 100 ms; anything else is the
// default.
func TestLabMTURaiseHold(t *testing.T) {
	for _, c := range []struct {
		lab, hold string
		want      time.Duration
	}{
		{"1", "2s", 2 * time.Second},
		{"1", "100ms", 100 * time.Millisecond},
		{"", "2s", 0},
		{"1", "", 0},
		{"1", "soon", 0},
		{"1", "10ms", 0},
		{"1", "10s", 0},
		{"1", "1h", 0},
	} {
		env := map[string]string{"THINKPOL_LAB": c.lab, "THINKPOL_LAB_MTU_RAISE_HOLD": c.hold}
		if got := labMTURaiseHold(func(k string) string { return env[k] }); got != c.want {
			t.Errorf("THINKPOL_LAB=%q THINKPOL_LAB_MTU_RAISE_HOLD=%q: %v, want %v", c.lab, c.hold, got, c.want)
		}
	}
	if d := platform().MTURaiseHold; d != 0 {
		t.Errorf("outside the lab the platform's hold is %v, want the default", d)
	}
}

// TestLabPathLegacyQueue: the path layer's legacy queue only in a lab
// node, only for a number of packets in range; anything else set there is
// refused rather than run as the product's queue.
func TestLabPathLegacyQueue(t *testing.T) {
	for _, c := range []struct {
		lab, queue string
		want       int
		err        bool
	}{
		{"1", "256", 256, false},
		{"1", "1", 1, false},
		{"1", "65536", 65536, false},
		{"1", "", 0, false},
		{"", "256", 0, false},
		{"0", "256", 0, false},
		{"1", "0", 0, true},
		{"1", "-3", 0, true},
		{"1", "65537", 0, true},
		{"1", "taildrop", 0, true},
	} {
		env := map[string]string{"THINKPOL_LAB": c.lab, "THINKPOL_LAB_PATH_LEGACY_QUEUE": c.queue}
		got, err := labPathLegacyQueue(func(k string) string { return env[k] })
		if got != c.want || (err != nil) != c.err {
			t.Errorf("THINKPOL_LAB=%q THINKPOL_LAB_PATH_LEGACY_QUEUE=%q: %d, %v; want %d, error %t", c.lab, c.queue, got, err, c.want, c.err)
		}
	}
}

// TestLabMapPoll: the map file's check period only in a lab node, only
// for a duration in range; anything else set there is refused rather than
// run at the agent's own.
func TestLabMapPoll(t *testing.T) {
	for _, c := range []struct {
		lab, poll string
		want      time.Duration
		err       bool
	}{
		{"1", "200ms", 200 * time.Millisecond, false},
		{"1", "100ms", 100 * time.Millisecond, false},
		{"1", "1h", time.Hour, false},
		{"1", "", 0, false},
		{"", "200ms", 0, false},
		{"0", "200ms", 0, false},
		{"1", "99ms", 0, true},
		{"1", "0", 0, true},
		{"1", "1h1ns", 0, true},
		{"1", "5", 0, true},
	} {
		env := map[string]string{"THINKPOL_LAB": c.lab, "THINKPOL_LAB_MAP_POLL": c.poll}
		got, err := labMapPoll(func(k string) string { return env[k] })
		if got != c.want || (err != nil) != c.err {
			t.Errorf("THINKPOL_LAB=%q THINKPOL_LAB_MAP_POLL=%q: %v, %v; want %v, error %t", c.lab, c.poll, got, err, c.want, c.err)
		}
	}
}
