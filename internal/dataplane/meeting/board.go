package meeting

import (
	"context"
	"time"
)

// Board is a place that passes notes on to who listens for their names. It may lose,
// repeat, delay and make up notes.
type Board interface {
	Open(ctx context.Context) (Conn, error)
	String() string
}

// Conn's Listen, Post and Close may be called at the same time as Read.
type Conn interface {
	// Listen replaces the names listened for.
	Listen(names []string) error
	Post(name string, note []byte) error
	// Read returns the next note under one of the names, at a pace that keeps a flood of them from costing
	// much. An error, a refused Listen or Post among them, ends the connection.
	Read() (note []byte, err error)
	Close() error
}

const (
	atOnce   = 3
	openFor  = 10 * time.Second
	answerIn = 10 * time.Second
)

// open's Conn is closed once ctx ends.
func open(ctx context.Context, b Board) (Conn, error) {
	octx, cancel := context.WithTimeout(ctx, openFor)
	defer cancel()
	c, err := b.Open(octx)
	if err != nil {
		return nil, err
	}
	context.AfterFunc(ctx, func() { _ = c.Close() })
	return c, nil
}
