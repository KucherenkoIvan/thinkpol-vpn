package nostr

import (
	"bufio"
	cryptorand "crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"sync"
	"time"
)

const (
	// maxMessage is many times a note's event. A longer message is read past.
	maxMessage  = 16 << 10
	maxFrame    = 1 << 20
	maxResponse = 16 << 10
	// maxRate, in bytes a second, is all that a relay gets this machine to read.
	maxRate = 100 << 10
	// A connection on which nothing came for idleFor, up to a quarter longer, is asked
	// whether it lives. Many servers close one after a minute of silence.
	idleFor = 40 * time.Second
	pongIn  = 20 * time.Second
	writeIn = 10 * time.Second
)

const (
	opContinued = 0x0
	opText      = 0x1
	opClose     = 0x8
	opPing      = 0x9
	opPong      = 0xa
	final       = 0x80
	reserved    = 0x70
	masked      = 0x80
)

// websocket is a client's end (RFC 6455), without extensions: text messages out, any
// message in. One goroutine reads.
type websocket struct {
	net.Conn
	r *bufio.Reader

	mu sync.Mutex // writing
}

// upgrade asks for a websocket on c, on which TLS is set up.
func upgrade(c net.Conn, host, path string) (*websocket, error) {
	key := make([]byte, 16)
	_, _ = cryptorand.Read(key)
	if _, err := fmt.Fprintf(c, "GET %s HTTP/1.1\r\nHost: %s\r\nConnection: Upgrade\r\nPragma: no-cache\r\nCache-Control: no-cache\r\n"+
		"User-Agent: Mozilla/5.0\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: %s\r\n\r\n",
		path, host, base64.StdEncoding.EncodeToString(key)); err != nil {
		return nil, err
	}
	limited := &io.LimitedReader{R: c, N: maxResponse}
	r := bufio.NewReader(limited)
	answer, err := http.ReadResponse(r, nil)
	if err != nil {
		return nil, fmt.Errorf("nostr: the relay's answer: %w", err)
	}
	if answer.StatusCode != http.StatusSwitchingProtocols {
		return nil, fmt.Errorf("nostr: no websocket at the relay: %s", answer.Status)
	}
	limited.N = 1<<63 - 1
	return &websocket{Conn: c, r: r}, nil
}

// message returns the next one that isn't too long.
func (w *websocket) message() ([]byte, error) {
	var m []byte
	tooLong := false
	for {
		op, p, err := w.frame()
		if err != nil {
			return nil, err
		}
		switch op &^ final {
		case opClose:
			return nil, errors.New("nostr: the relay closed the connection")
		case opPing:
			if err := w.write(opPong, p); err != nil {
				return nil, err
			}
			continue
		case opPong:
			continue
		case opContinued:
		default:
			m, tooLong = nil, false
		}
		if tooLong = tooLong || p == nil || len(m)+len(p) > maxMessage; !tooLong {
			m = append(m, p...)
		}
		if op&final != 0 {
			if !tooLong {
				return m, nil
			}
			m, tooLong = nil, false
		}
	}
}

var errFrame = errors.New("nostr: the relay sent something else than a frame")

// frame returns the next one's first byte and content: nil for one past maxMessage.
func (w *websocket) frame() (op byte, p []byte, err error) {
	if err := w.await(); err != nil {
		return 0, nil, err
	}
	_ = w.SetReadDeadline(time.Now().Add(pongIn))
	var h [2]byte
	if _, err := io.ReadFull(w.r, h[:]); err != nil {
		return 0, nil, err
	}
	size := uint64(h[1]) // with a mask's bit, which no server sets, it is over 127
	switch size {
	case 126:
		var long uint16
		err = binary.Read(w.r, binary.BigEndian, &long)
		size = uint64(long)
	case 127:
		err = binary.Read(w.r, binary.BigEndian, &size)
	}
	if err != nil {
		return 0, nil, err
	}
	if h[0]&reserved != 0 || h[1] > 127 || size > maxFrame {
		return 0, nil, errFrame
	}
	if size > maxMessage {
		_, err = io.CopyN(io.Discard, w.r, int64(size)) //nolint:gosec // at most maxFrame
	} else {
		p = make([]byte, size)
		_, err = io.ReadFull(w.r, p)
	}
	time.Sleep(time.Duration(size+100) * time.Second / maxRate) //nolint:gosec // at most maxFrame
	return h[0], p, err
}

// await returns once a frame begins, and asks the relay for one when it is silent.
func (w *websocket) await() error {
	_ = w.SetReadDeadline(time.Now().Add(idleFor + rand.N(idleFor/4))) //nolint:gosec // timing spread, not a secret
	_, err := w.r.Peek(1)
	if !errors.Is(err, os.ErrDeadlineExceeded) {
		return err
	}
	if err := w.write(opPing, nil); err != nil {
		return err
	}
	_ = w.SetReadDeadline(time.Now().Add(pongIn))
	_, err = w.r.Peek(1)
	return err
}

func (w *websocket) write(op byte, p []byte) error {
	b := []byte{final | op}
	switch {
	case len(p) < 126:
		b = append(b, masked|byte(len(p)))
	case len(p) <= 0xffff:
		b = binary.BigEndian.AppendUint16(append(b, masked|126), uint16(len(p)))
	default:
		return errors.New("nostr: a message too long to send")
	}
	var mask [4]byte
	_, _ = cryptorand.Read(mask[:])
	b = append(b, mask[:]...)
	for i, c := range p {
		b = append(b, c^mask[i%len(mask)])
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	_ = w.SetWriteDeadline(time.Now().Add(writeIn))
	_, err := w.Conn.Write(b)
	return err
}
