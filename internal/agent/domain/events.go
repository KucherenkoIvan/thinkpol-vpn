package domain

// Event is an edge, recorded once when it happens.
type Event uint8

const (
	// A map, the first one too, has no section for the node.
	RemovedFromSpace Event = iota + 1
	BackInSpace
	// The map asks of the node what it doesn't do as it runs (Fits), or no longer.
	MismatchBegan
	MismatchEnded
	// The section taken asks for parts that the node rejects.
	PartsRejected
	// A device's data plane came up.
	Connected
)
