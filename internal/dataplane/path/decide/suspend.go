package decide

import "time"

const (
	// A link without traffic is kept this long.
	keptAwake = 3 * time.Minute
	// KeptResting is how long while the machine rests: WireGuard's own timers fire up to
	// 15.3 s after the last packet, and would wake the link again.
	KeptResting = 16 * time.Second
)

// Quiet: a link's latest traffic, 0 for none since it was quiet, is as long ago as the
// link is kept: by kept if the machine rests.
func Quiet(now, traffic int64, rests bool, kept time.Duration) bool {
	if !rests {
		kept = keptAwake
	}
	return traffic == 0 || now-traffic >= int64(kept)
}

// KeptNext is how long a link that had been kept for kept, and was woken after away, is
// kept from now on while the machine rests. One that sends often isn't to dial each time.
func KeptNext(kept, away time.Duration) time.Duration {
	if away < kept {
		return min(2*kept, keptAwake)
	}
	return KeptResting
}
