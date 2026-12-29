// Package nostrtest is a small Nostr relay for tests and the lab. It checks events as
// NIP-01 has it, passes them on and keeps none.
package nostrtest

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/btcsuite/btcd/btcec/v2/schnorr"
	"golang.org/x/net/websocket"
)

// Relay is an http.Handler. Its zero value is ready.
type Relay struct {
	mu   sync.Mutex
	subs map[*client]map[string]filter
	// Refuse, if set, is why no event is taken.
	Refuse string
}

type client struct {
	ws *websocket.Conn
	mu sync.Mutex
}

func (c *client) send(message ...any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	_ = c.ws.SetWriteDeadline(time.Now().Add(10 * time.Second))
	_ = websocket.JSON.Send(c.ws, message)
	_ = c.ws.SetWriteDeadline(time.Time{}) // else a later pong is past it
}

type filter struct {
	Kinds []int    `json:"kinds"`
	D     []string `json:"#d"`
}

type event struct {
	ID        string     `json:"id"`
	PublicKey string     `json:"pubkey"`
	CreatedAt int64      `json:"created_at"`
	Kind      int        `json:"kind"`
	Tags      [][]string `json:"tags"`
	Content   string     `json:"content"`
	Signature string     `json:"sig"`
}

func (r *Relay) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	websocket.Server{Handler: r.serve}.ServeHTTP(w, req)
}

func (r *Relay) serve(ws *websocket.Conn) {
	c := &client{ws: ws}
	defer func() {
		r.mu.Lock()
		delete(r.subs, c)
		r.mu.Unlock()
	}()
	c.send("AUTH", "a challenge nobody has to take")
	for {
		var m []json.RawMessage
		if websocket.JSON.Receive(ws, &m) != nil {
			return
		}
		if err := r.take(c, m); err != nil {
			c.send("NOTICE", err.Error())
		}
	}
}

func (r *Relay) take(c *client, m []json.RawMessage) error {
	var kind string
	if len(m) < 2 {
		return errors.New("too short")
	}
	if err := json.Unmarshal(m[0], &kind); err != nil {
		return err
	}
	switch {
	case kind == "EVENT":
		return r.event(c, m[1])
	case kind == "REQ" && len(m) == 3:
		var id string
		var f filter
		if err := errors.Join(json.Unmarshal(m[1], &id), json.Unmarshal(m[2], &f)); err != nil {
			return err
		}
		r.mu.Lock()
		if r.subs == nil {
			r.subs = map[*client]map[string]filter{}
		}
		if r.subs[c] == nil {
			r.subs[c] = map[string]filter{}
		}
		r.subs[c][id] = f
		r.mu.Unlock()
		c.send("EOSE", id)
		return nil
	}
	return errors.New("not known here")
}

func (r *Relay) event(from *client, raw json.RawMessage) error {
	var e event
	if err := json.Unmarshal(raw, &e); err != nil {
		return err
	}
	if err := e.check(); err != nil {
		from.send("OK", e.ID, false, "invalid: "+err.Error())
		return nil
	}
	if r.Refuse != "" {
		from.send("OK", e.ID, false, r.Refuse)
		return nil
	}
	from.send("OK", e.ID, true, "")
	r.mu.Lock()
	defer r.mu.Unlock()
	for c, subs := range r.subs {
		for id, f := range subs {
			if f.matches(e) {
				go c.send("EVENT", id, raw)
			}
		}
	}
	return nil
}

func (f filter) matches(e event) bool {
	return slices.Contains(f.Kinds, e.Kind) &&
		slices.ContainsFunc(e.Tags, func(t []string) bool { return len(t) > 1 && t[0] == "d" && slices.Contains(f.D, t[1]) })
}

func (e event) check() error {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode([]any{0, e.PublicKey, e.CreatedAt, e.Kind, e.Tags, e.Content}); err != nil {
		return err
	}
	id := sha256.Sum256(bytes.TrimSpace(b.Bytes()))
	if hex.EncodeToString(id[:]) != e.ID {
		return errors.New("another id")
	}
	key, err := hex.DecodeString(e.PublicKey)
	if err != nil {
		return err
	}
	public, err := schnorr.ParsePubKey(key)
	if err != nil {
		return err
	}
	sig, err := hex.DecodeString(e.Signature)
	if err != nil {
		return err
	}
	signature, err := schnorr.ParseSignature(sig)
	if err != nil {
		return err
	}
	if !signature.Verify(id[:], public) {
		return errors.New("not signed by its key")
	}
	for _, t := range e.Tags {
		if len(t) > 1 && t[0] == "expiration" {
			if at, err := strconv.ParseInt(t[1], 10, 64); err != nil || at < time.Now().Unix() {
				return errors.New("expired")
			}
		}
	}
	return nil
}
