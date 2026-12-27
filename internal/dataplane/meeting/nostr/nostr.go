// Package nostr is meeting's board at public Nostr relays (NIP-01): a websocket over
// TLS, on which text messages, JSON lists, go both ways.
//
// A note is an event of an ephemeral kind, which relays pass on and don't keep, with
// the note's name as its "d" tag, an expiration, and the note as its content. Relays
// take only signed events, so each has a key of its own that is thrown away. Who
// signed an event that comes back is nothing to a reader: a note proves itself.
//
// The TLS hello is that of a browser that opens a websocket, and the relay's
// certificate is checked as a browser would: who is in between sees neither names nor
// notes.
//
// A relay is a stranger. Its messages are read at [maxRate] and no longer than
// [maxMessage], and what isn't an event with a note in it is skipped, but for a refusal
// (CLOSED, or OK with false), which ends the connection: another relay may do.
package nostr

import (
	"context"
	cryptorand "crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"time"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/btcec/v2/schnorr"
	utls "github.com/refraction-networking/utls"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/meeting"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// noteKind is an ephemeral one (NIP-01: 20000 to 29999) that public relays pass on.
const noteKind = 21517

type Relay struct {
	URL string // wss://host[:port][/path]
	// Address is the host's: no name is looked up.
	Address netip.AddrPort
	Dial    func(ctx context.Context, network, address string) (net.Conn, error)
	Roots   *x509.CertPool // nil: the system's
}

func (r Relay) String() string { return r.URL }

func (r Relay) Open(ctx context.Context) (meeting.Conn, error) {
	u, err := url.Parse(r.URL)
	if err != nil {
		return nil, fmt.Errorf("nostr: %w", err)
	}
	c, err := r.Dial(ctx, "tcp", r.Address.String())
	if err != nil {
		return nil, fmt.Errorf("nostr: %w", err)
	}
	stop := context.AfterFunc(ctx, func() { _ = c.Close() })
	defer stop()
	w, err := connect(ctx, c, u, r.Roots)
	if err != nil {
		_ = c.Close()
		return nil, err
	}
	id := make([]byte, 8)
	_, _ = cryptorand.Read(id)
	return &conn{w, hex.EncodeToString(id)}, nil
}

func connect(ctx context.Context, c net.Conn, u *url.URL, roots *x509.CertPool) (*websocket, error) {
	hello, err := utls.UTLSIdToSpec(utls.HelloChrome_Auto)
	if err != nil {
		return nil, fmt.Errorf("nostr: %w", err)
	}
	// For a websocket Chrome offers HTTP/1.1 alone, and no settings for HTTP/2.
	hello.Extensions = slices.DeleteFunc(hello.Extensions, func(e utls.TLSExtension) bool {
		switch e := e.(type) {
		case *utls.ALPNExtension:
			e.AlpnProtocols = []string{"http/1.1"}
		case *utls.ApplicationSettingsExtension, *utls.ApplicationSettingsExtensionNew:
			return true
		}
		return false
	})
	t := utls.UClient(c, &utls.Config{ServerName: u.Hostname(), RootCAs: roots}, utls.HelloCustom)
	if err := t.ApplyPreset(&hello); err != nil {
		return nil, fmt.Errorf("nostr: %w", err)
	}
	if err := t.HandshakeContext(ctx); err != nil {
		return nil, fmt.Errorf("nostr: TLS handshake: %w", err)
	}
	return upgrade(t, u.Host, u.RequestURI())
}

type conn struct {
	*websocket
	id string // of the one subscription
}

func (c *conn) send(message ...any) error {
	b, err := json.Marshal(message)
	if err != nil {
		return err
	}
	return c.write(opText, b)
}

type filter struct {
	Kinds []int    `json:"kinds"`
	Names []string `json:"#d"`
}

// Listen: a REQ with the id of an earlier one takes its place.
func (c *conn) Listen(names []string) error {
	return c.send("REQ", c.id, filter{[]int{noteKind}, names})
}

func (c *conn) Post(name string, note []byte) error {
	e, err := newEvent(name, note, time.Now())
	if err != nil {
		return err
	}
	return c.send("EVENT", e)
}

func (c *conn) Read() ([]byte, error) {
	for {
		m, err := c.message()
		if err != nil {
			return nil, err
		}
		if note, err := parse(m); note != nil || err != nil {
			return note, err
		}
	}
}

// parse returns the note in a relay's message, an error if the message is a refusal,
// and neither for anything else.
func parse(m []byte) (note []byte, err error) {
	var parts []json.RawMessage
	var kind string
	if json.Unmarshal(m, &parts) != nil || len(parts) < 3 || json.Unmarshal(parts[0], &kind) != nil {
		return nil, nil
	}
	switch kind {
	case "EVENT":
		var e struct {
			Content string `json:"content"`
		}
		if json.Unmarshal(parts[2], &e) != nil {
			return nil, nil
		}
		note, _ = base64.StdEncoding.DecodeString(e.Content)
		if len(note) == 0 {
			return nil, nil
		}
		return note, nil
	case "OK":
		if string(parts[2]) == "false" {
			return nil, refused(parts[2:])
		}
	case "CLOSED":
		return nil, refused(parts[2:])
	}
	return nil, nil
}

func refused(why []json.RawMessage) error {
	s := string(why[len(why)-1])
	return fmt.Errorf("nostr: refused: %.100q", s)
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

func newEvent(name string, note []byte, now time.Time) (event, error) {
	key, err := btcec.NewPrivateKey()
	if err != nil {
		return event{}, err
	}
	e := event{
		PublicKey: hex.EncodeToString(schnorr.SerializePubKey(key.PubKey())),
		CreatedAt: now.Unix(), Kind: noteKind,
		Tags:    [][]string{{"d", name}, {"expiration", fmt.Sprint(now.Add(transport.MaxClockSkew).Unix())}},
		Content: base64.StdEncoding.EncodeToString(note),
	}
	id, err := e.hash()
	if err != nil {
		return event{}, err
	}
	sig, err := schnorr.Sign(key, id[:])
	if err != nil {
		return event{}, err
	}
	e.ID, e.Signature = hex.EncodeToString(id[:]), hex.EncodeToString(sig.Serialize())
	return e, nil
}

// hash is the event's id. Nothing in one of ours needs the escapes in which JSON
// encoders differ.
func (e event) hash() ([sha256.Size]byte, error) {
	b, err := json.Marshal([]any{0, e.PublicKey, e.CreatedAt, e.Kind, e.Tags, e.Content})
	return sha256.Sum256(b), err
}
