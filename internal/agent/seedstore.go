package agent

import (
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/worker"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// seedStore is a worker's blobs.Store: a worker keeps nothing on disk.
type seedStore struct{ seeds *worker.Seeds }

func (s seedStore) Load(ref netmap.BlobRef) []byte { return s.seeds.Get(ref.SHA256) }

func (s seedStore) Save(netmap.BlobRef, []byte) error { return nil }

// Prune leaves the seeds alone: retainSeeds drops those a new map doesn't name.
func (s seedStore) Prune([]netmap.BlobRef) error { return nil }

// Index is empty: a server needs no stand-ins, it uses no list itself.
func (s seedStore) Index() []netmap.BlobRef { return nil }
