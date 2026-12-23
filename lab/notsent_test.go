//go:build lab

package lab_test

import (
	"testing"
	"time"
)

// notsentRTT bounds the overlay's median round trip under a saturating
// TCP upload at 2 Mbit/s and sendQueueRTT with the kernel's default
// buffers and the product's unsent bound. Measured (TP-305's Notes, 3
// runs each): 243–267 ms with auto (which stays at its 16 KiB floor
// there), 236–253 ms with a fixed 16 KiB; with the kernel's own bound
// (unsent_limit_bytes 0, master's socket) 718–764 ms (TP-302: 720 ms).
const notsentRTT = 400 * time.Millisecond

// notsentHandshakeLate bounds how long after falling due each handshake
// completes in that cell: lost ones retried (0.5 s each at the lab's timer
// scale) on a busy machine. Measured: 0.27–0.28 s with auto, 0.27–0.50 s with a
// fixed 16 KiB, where the kernel's own bound has every retry answered too
// late and the handshake completes 6.8–7.2 s late, once the session
// expired.
const notsentHandshakeLate = 3 * time.Second

// TestNotSentLowatUnderSaturation (TP-305) is a saturating upload with what the product runs: the kernel's default buffers and the
// product's unsent bound on the outer TCP. Packets queued behind the
// upload wait in the link's queue, where its WireGuard control lane and
// CoDel act, not in the kernel's: WireGuard's handshakes complete on time
// (notsentHandshakeLate) and the pings' median round trip stays under
// notsentRTT. unsent_limit_bytes 0, the kernel's own bound, fails both.
func TestNotSentLowatUnderSaturation(t *testing.T) {
	t.Parallel()
	k := newSendQueueLab(t)
	c := k.run(2, 30*time.Second)
	t.Logf("TP305 %s", c)
	if c.handshakes < 2 {
		t.Errorf("%d WireGuard handshakes completed in %v of saturation, want 2 or more (a rekey every %v)", c.handshakes, c.dur, rekeyAfter())
	}
	if c.hsExtra > notsentHandshakeLate {
		t.Errorf("a handshake completed %v after it fell due, want within %v", c.hsExtra, notsentHandshakeLate)
	}
	if c.pingMedian <= 0 || c.pingMedian > notsentRTT {
		t.Errorf("median overlay round trip under load %v, want at most %v", c.pingMedian, notsentRTT)
	}
}

// TestNotSentLowatFollowsTheRate: under an upload at 100 Mbit/s and sendQueueRTT the
// product's unsent bound leaves its 16 KiB floor, too little there, and doesn't run
// away. Goodput isn't judged: it is the machine's. On a loaded one single uploads got
// 20–74 Mbit/s with the bound and without it alike, their sockets with nothing unsent.
// The bound follows what the link gets, and leaves the floor from 8 Mbit/s.
func TestNotSentLowatFollowsTheRate(t *testing.T) {
	t.Parallel()
	const (
		floor = 16 << 10
		// A third of 100 Mbit/s times the path with its queue full, 0.8 MB,
		// is the most the rule rests at; the rule's own ceiling is 4 MiB.
		most = 1 << 20
	)
	k := newSendQueueLab(t)
	c := k.run(100, 20*time.Second)
	t.Logf("TP305 %s", c)
	if c.boundLo <= floor || c.boundHi > most {
		t.Errorf("the link's unsent bound over the second half %d–%d B, want over %d and at most %d", c.boundLo, c.boundHi, floor, most)
	}
}
