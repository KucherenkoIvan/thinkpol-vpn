package transport

import "strconv"

// Health is a transport's verdict on one of its links. The path layer acts on it,
// never on the numbers behind it (Link.Diag); a redial for loss also needs the
// path layer's own meter to agree (docs/design/link-health.md).
type Health uint8

const (
	Healthy Health = iota
	// Degraded: the link works, worse than a fresh one may.
	Degraded
	// Down: the link no longer carries.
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

type Report struct {
	Health Health
	Reason string
}

func (r Report) String() string {
	if r.Reason == "" {
		return r.Health.String()
	}
	return r.Health.String() + ": " + r.Reason
}
