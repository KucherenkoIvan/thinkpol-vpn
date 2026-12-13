package transport

import "strconv"

// Health is a transport's verdict on one of its links (Link.Health). The
// path layer acts on it, never on the numbers behind it (Link.Diag); for
// now, until TP-323 drops it, a redial for loss also needs the path
// layer's own meter to agree (docs/design/link-health.md).
type Health uint8

const (
	// Healthy is the zero value: nothing the transport sees is wrong.
	Healthy Health = iota
	// Degraded: the link works, worse than a fresh one may.
	Degraded
	// Down: the link no longer carries; the path layer closes it.
	Down
)

func (h Health) String() string {
	switch h {
	case Healthy:
		return "healthy"
	case Degraded:
		return "degraded"
	case Down:
		return "down"
	}
	return "health(" + strconv.Itoa(int(h)) + ")"
}

// Report is a link's health and, unless healthy, a short reason of its
// transport's ("loss").
type Report struct {
	Health Health
	Reason string
}

// String is the report as the status shows it: "healthy", "degraded: loss".
func (r Report) String() string {
	if r.Reason == "" {
		return r.Health.String()
	}
	return r.Health.String() + ": " + r.Reason
}
