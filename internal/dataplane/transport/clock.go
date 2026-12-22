package transport

import "time"

// MaxClockSkew is how far nodes' clocks may disagree. It is also the window a
// captured message can be replayed in, which a replay memory must cover.
const MaxClockSkew = 5 * time.Minute

// FreshUnix reports whether a message sealed at sent, uint32 Unix seconds, is
// within MaxClockSkew of now either way.
func FreshUnix(sent uint32, now time.Time) bool { return FreshWithin(sent, now, MaxClockSkew) }

// FreshWithin reads the distance mod 2^32 as signed, so it holds across the wrap
// of uint32 seconds in 2106.
func FreshWithin(sent uint32, now time.Time, window time.Duration) bool {
	d := time.Duration(int32(uint32(now.Unix())-sent)) * time.Second
	return d <= window && d >= -window
}

// StartRule: a receiver whose memory of what it admitted starts empty refuses
// what was sealed before the Unix second it started in, which could be a passive
// tap's replays of what its predecessor took. The zero StartRule refuses nothing.
// See udp's doc.go, "What a receiver accepts".
type StartRule struct {
	at      time.Time // with the clock's monotonic reading
	elapsed func(start, now time.Time) time.Duration
}

// StartedAt's elapsed is now.Sub(start) outside tests.
func StartedAt(now time.Time, elapsed func(start, now time.Time) time.Duration) StartRule {
	return StartRule{at: now, elapsed: elapsed}
}

func (r StartRule) At() time.Time { return r.at }

// Refuses reads the start on today's wall clock: now less the monotonic time
// since. So a clock stepped back (an NTP sync) doesn't refuse every sender for as
// long as the step, and one stepped forward doesn't let in what was sealed in the
// gap.
func (r StartRule) Refuses(sent uint32, now time.Time) bool {
	if r.elapsed == nil {
		return false
	}
	started := uint32(now.Add(-r.elapsed(r.at, now)).Unix())
	return int32(started-sent) > 0 // wraps in 2106, as the sealed send time does
}
