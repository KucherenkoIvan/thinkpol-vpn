package transport

import (
	"context"
	"io"
	"sync"
)

// Inbox is a queue a transport feeds and a reader drains. A sender that must
// block, or picks among queues and closings, uses Queue and Done. Whatever is
// still queued when it closes is dropped.
type Inbox[T any] struct {
	queue     chan T
	done      chan struct{}
	closeOnce sync.Once
	closeErr  error
}

func NewInbox[T any](depth int) *Inbox[T] {
	return &Inbox[T]{queue: make(chan T, depth), done: make(chan struct{})}
}

func (i *Inbox[T]) Queue() chan<- T { return i.queue }

func (i *Inbox[T]) Done() <-chan struct{} { return i.done }

func (i *Inbox[T]) Closed() bool {
	select {
	case <-i.done:
		return true
	default:
		return false
	}
}

func (i *Inbox[T]) Len() int { return len(i.queue) }

func (i *Inbox[T]) TrySend(v T) bool {
	select {
	case i.queue <- v:
		return true
	default:
		return false
	}
}

// Recv doesn't deliver an item that arrives as the inbox closes.
func (i *Inbox[T]) Recv(ctx context.Context) (T, error) {
	var zero T
	if i.Closed() {
		return zero, i.closeErr
	}
	select {
	case <-i.done:
	case <-ctx.Done():
		return zero, ctx.Err()
	case v := <-i.queue:
		if !i.Closed() {
			return v, nil
		}
	}
	return zero, i.closeErr
}

// Err is nil before the inbox closes.
func (i *Inbox[T]) Err() error {
	select {
	case <-i.done:
		return i.closeErr
	default:
		return nil
	}
}

// Close reports whether this call closed the inbox; later ones change nothing.
func (i *Inbox[T]) Close(cause error) bool {
	first := false
	i.closeOnce.Do(func() {
		first = true
		i.closeErr = ClosedError(cause)
		close(i.done)
	})
	return first
}

// ReadPacketFrom is a link's ReadPacket. A packet longer than p is dropped.
func ReadPacketFrom(i *Inbox[[]byte], p []byte) (int, error) {
	packet, err := i.Recv(context.Background())
	if err != nil {
		return 0, err
	}
	if len(packet) > len(p) {
		return 0, io.ErrShortBuffer
	}
	return copy(p, packet), nil
}
