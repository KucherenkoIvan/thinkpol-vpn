// Transport-go is an example of a transport plugin for thinkpol, a VPN: a program that carries
// the VPN's encrypted packets between two machines. This one passes them through a TCP connection
// as they are, each behind its length in 2 bytes, and begins with the SHA-256 of the link's
// secret.
//
// It is for reading and copying, not for use: it hides nothing from anybody on the way, and
// whoever records its first bytes can connect with them again.
//
// thinkpol starts it, as the package transportplugin explains. It takes no arguments and no
// options, and its links need an address with a port.
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	pluginv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/plugin/v1"
	"github.com/KucherenkoIvan/thinkpol-vpn/transportplugin"
)

func main() { transportplugin.Serve(&passThrough{waiting: map[uint64]net.Conn{}}) }

type passThrough struct {
	pluginv1.UnimplementedTransportServiceServer

	mu      sync.Mutex
	last    uint64
	waiting map[uint64]net.Conn // announced, not yet taken by a Link call
}

func (*passThrough) Describe(context.Context, *pluginv1.DescribeRequest) (*pluginv1.DescribeResponse, error) {
	return &pluginv1.DescribeResponse{Name: "pass-through", Version: "1"}, nil
}

// Link is one link's whole life.
func (t *passThrough) Link(stream pluginv1.TransportService_LinkServer) error {
	first, err := stream.Recv()
	if err != nil {
		return err
	}
	var c net.Conn
	if d := first.GetDial(); d != nil {
		if c, err = dial(stream.Context(), d); err != nil {
			return err
		}
	} else if c = t.take(first.GetAccept()); c == nil {
		return errors.New("no such link waits")
	}
	defer func() { _ = c.Close() }()
	if err := stream.Send(&pluginv1.LinkResponse{}); err != nil { // the link is open
		return err
	}
	go func() {
		_ = send(stream, c)
		_ = c.Close() // ends receive too
	}()
	return receive(stream, c)
}

func dial(ctx context.Context, d *pluginv1.Dial) (net.Conn, error) {
	var dialer net.Dialer
	c, err := dialer.DialContext(ctx, "tcp", d.GetAddress())
	if err != nil {
		return nil, err
	}
	hello := sha256.Sum256(d.GetCredential())
	if _, err := c.Write(hello[:]); err != nil {
		_ = c.Close()
		return nil, err
	}
	return c, nil
}

// send writes thinkpol's packets to the connection, each behind its length.
func send(stream pluginv1.TransportService_LinkServer, c net.Conn) error {
	w := bufio.NewWriterSize(c, 64<<10)
	for {
		m, err := stream.Recv()
		if err != nil {
			return err
		}
		for _, p := range m.GetPackets() {
			_, _ = w.Write(binary.BigEndian.AppendUint16(nil, uint16(len(p))))
			_, _ = w.Write(p)
		}
		if err := w.Flush(); err != nil {
			return err
		}
	}
}

// receive hands thinkpol what comes from the connection: all whole packets that are
// already here in one message.
func receive(stream pluginv1.TransportService_LinkServer, c net.Conn) error {
	r := bufio.NewReaderSize(c, 64<<10)
	for {
		var packets [][]byte
		for len(packets) == 0 || wholePacket(r) {
			var size [2]byte
			if _, err := io.ReadFull(r, size[:]); err != nil {
				return ended(err)
			}
			p := make([]byte, binary.BigEndian.Uint16(size[:]))
			if _, err := io.ReadFull(r, p); err != nil {
				return ended(err)
			}
			packets = append(packets, p)
		}
		if err := stream.Send(&pluginv1.LinkResponse{Packets: packets}); err != nil {
			return err
		}
	}
}

func wholePacket(r *bufio.Reader) bool {
	if r.Buffered() < 2 {
		return false
	}
	size, _ := r.Peek(2)
	return r.Buffered() >= 2+int(binary.BigEndian.Uint16(size))
}

func ended(err error) error { return fmt.Errorf("the connection ended: %w", err) }

// Listen lets the peers of its latest request in, by the hash of their credential.
func (t *passThrough) Listen(stream pluginv1.TransportService_ListenServer) error {
	first, err := stream.Recv()
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", first.GetAddress())
	if err != nil {
		return err
	}
	var mu sync.Mutex // of peers and of sending
	peers := first.GetPeers()
	if err := stream.Send(&pluginv1.ListenResponse{}); err != nil {
		_ = ln.Close()
		return err
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				var hello [sha256.Size]byte
				_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
				_, err := io.ReadFull(c, hello[:])
				_ = c.SetReadDeadline(time.Time{})
				mu.Lock()
				defer mu.Unlock()
				for _, p := range peers {
					if want := sha256.Sum256(p.GetCredential()); err == nil && bytes.Equal(hello[:], want[:]) {
						_ = stream.Send(&pluginv1.ListenResponse{Peer: p.GetId(), Link: t.wait(c)})
						return
					}
				}
				_ = c.Close()
			}()
		}
	}()
	for {
		m, err := stream.Recv()
		if err != nil { // thinkpol is done listening
			return ln.Close()
		}
		mu.Lock()
		peers = m.GetPeers()
		mu.Unlock()
	}
}

// wait keeps c until thinkpol takes it, for 10 seconds at most.
func (t *passThrough) wait(c net.Conn) uint64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.last++
	id := t.last
	t.waiting[id] = c
	time.AfterFunc(10*time.Second, func() {
		if c := t.take(id); c != nil {
			_ = c.Close()
		}
	})
	return id
}

func (t *passThrough) take(id uint64) net.Conn {
	t.mu.Lock()
	defer t.mu.Unlock()
	c := t.waiting[id]
	delete(t.waiting, id)
	return c
}
