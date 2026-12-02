package reality

import (
	"context"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/sha512"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"time"

	utls "github.com/refraction-networking/utls"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// ErrNotAuthenticated is a dial whose far end didn't prove it holds the
// listener's key: it answered with a certificate of its own (a real site
// the connection was spliced to, or a man in the middle).
var ErrNotAuthenticated = errors.New("reality: the server didn't authenticate")

// Dial implements transport.Dialer.
func (t *Transport) Dial(ctx context.Context, endpoint string, cfg transport.DialConfig) (transport.Link, error) {
	dt, err := checkDial(endpoint, cfg)
	if err != nil {
		return nil, err
	}
	tcp, err := t.dialTCP(ctx, dt.addr.String())
	if err != nil {
		return nil, fmt.Errorf("reality: %w", err)
	}
	tlsConn, err := t.handshake(ctx, tcp, dt.settings, dt.id)
	if err != nil {
		_ = tcp.Close()
		return nil, err
	}
	unsent, err := t.boundUnsent(tcp)
	if err != nil {
		_ = tlsConn.Close()
		return nil, fmt.Errorf("reality: %w", err)
	}
	return t.bounded(newLink(tlsConn, tcp, cfg.Shaping, t.sent, nil), unsent), nil
}

// DefaultConnectTimeout bounds one TCP connect (Options.ConnectTimeout).
// The kernel retries an unanswered SYN on the same 5-tuple (after 1 s,
// then 2 s more), and on a path that blackholes some 5-tuples the retry
// shares the first one's fate, while a fresh socket, from a new source
// port, is a fresh draw: 2 s leaves a SYN lost once its retry plus a
// round trip of up to a second.
const DefaultConnectTimeout = 2 * time.Second

// dialTCP connects to addr, each attempt on a fresh socket bounded by
// the transport's connect timeout.
func (t *Transport) dialTCP(ctx context.Context, addr string) (net.Conn, error) {
	d := net.Dialer{Control: t.control}
	return connect(ctx, d.DialContext, addr, t.connect)
}

// ConnectTimeout is the bound on each TCP connect of a dial
// (Options.ConnectTimeout).
func (t *Transport) ConnectTimeout() time.Duration { return t.connect }

// NotSentLowat is the bound on each link's unsent bytes
// (Options.NotSentLowat; 0: the kernel's default; transport.NotSentAuto:
// each link's own).
func (t *Transport) NotSentLowat() int { return t.notsent }

// boundUnsent sets a new link's unsent bound on its socket, and returns
// it: Options.NotSentLowat, or under transport.NotSentAuto
// transport.NotSentAutoMin until the path layer's view of the link
// arrives (link.ObservePath).
func (t *Transport) boundUnsent(tcp net.Conn) (int, error) {
	n := t.notsent
	if n == transport.NotSentAuto {
		n = transport.NotSentAutoMin
	}
	return n, transport.SetTCPNotSentLowat(tcp, n)
}

// bounded records on l the unsent bound boundUnsent set, and whether
// path's view re-sets it.
func (t *Transport) bounded(l *link, unsent int) *link {
	l.unsent.Store(int64(unsent))
	l.auto = t.notsent == transport.NotSentAuto
	return l
}

// connect dials addr over TCP with dial, each attempt on a fresh socket
// given at most attempt, until one connects, one fails for another
// reason than its time running out, or ctx ends.
func connect(ctx context.Context, dial func(context.Context, string, string) (net.Conn, error), addr string, attempt time.Duration) (net.Conn, error) {
	for {
		actx, cancel := context.WithTimeout(ctx, attempt)
		c, err := dial(actx, "tcp", addr)
		timedOut := actx.Err() != nil
		cancel()
		if err == nil || ctx.Err() != nil || !timedOut {
			return c, err
		}
	}
}

// handshake runs the client side: a Chrome ClientHello with the short id
// sealed in its session id, and a server certificate that must prove the
// listener's key. A real certificate fails the dial only after the
// handshake completes, as a browser's preconnect it never used would end,
// rather than with an alert no browser sends to a site whose certificate
// is valid.
func (t *Transport) handshake(ctx context.Context, tcp net.Conn, ds dialSettings, id shortID) (*utls.UConn, error) {
	var authKey []byte
	authenticated := false
	uc := utls.UClient(tcp, &utls.Config{
		ServerName:                  ds.serverName,
		InsecureSkipVerify:          true, // VerifyPeerCertificate is the check
		SessionTicketsDisabled:      true,
		DynamicRecordSizingDisabled: true, // one write, one record: shaping sizes records
		VerifyPeerCertificate: func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
			authenticated = provesKey(rawCerts, authKey)
			return nil
		},
	}, utls.HelloChrome_Auto)
	if err := uc.BuildHandshakeState(); err != nil {
		return nil, fmt.Errorf("reality: build the ClientHello: %w", err)
	}
	var err error
	if authKey, err = sealHello(uc, ds.serverKey, id, uint32(t.now().Unix())); err != nil {
		return nil, err
	}
	if err := uc.HandshakeContext(ctx); err != nil {
		return nil, fmt.Errorf("reality: TLS handshake: %w", err)
	}
	if !authenticated {
		_ = uc.Close()
		return nil, ErrNotAuthenticated
	}
	return uc, nil
}

// sealHello seals id and sent into the session id of uc's ClientHello,
// built but not yet sent, and returns the auth key the listener's
// certificate must prove.
func sealHello(uc *utls.UConn, serverKey *ecdh.PublicKey, id shortID, sent uint32) ([]byte, error) {
	hello := uc.HandshakeState.Hello
	if len(hello.Raw) < sessionIDOffset+sessionIDSize || hello.Raw[sessionIDOffset-1] != sessionIDSize {
		return nil, errors.New("reality: the ClientHello has no 32-byte session id")
	}
	priv := clientShare(uc)
	if priv == nil {
		return nil, errors.New("reality: the ClientHello has no X25519 key share")
	}
	shared, err := priv.ECDH(serverKey)
	if err != nil {
		return nil, fmt.Errorf("reality: %w", err)
	}
	authKey, aead, err := sealKey(shared, hello.Random)
	if err != nil {
		return nil, fmt.Errorf("reality: %w", err)
	}
	clear(hello.Raw[sessionIDOffset : sessionIDOffset+sessionIDSize])
	seal(aead, hello.Raw, hello.Random, id, sent)
	hello.SessionId = hello.Raw[sessionIDOffset : sessionIDOffset+sessionIDSize]
	return authKey, nil
}

// clientShare is the private half of the share the seal is keyed with,
// chosen by the listener's rule (parseHello): the standalone X25519 share,
// else X25519MLKEM768's X25519 half.
func clientShare(uc *utls.UConn) *ecdh.PrivateKey {
	keys := uc.HandshakeState.State13.KeyShareKeys
	if keys == nil {
		return nil
	}
	if keys.Ecdhe != nil {
		return keys.Ecdhe
	}
	return keys.MlkemEcdhe
}

// provesKey reports whether the leaf is REALITY's: an Ed25519 key whose
// certificate signature is HMAC-SHA512(auth key, public key).
func provesKey(rawCerts [][]byte, authKey []byte) bool {
	if len(rawCerts) == 0 || authKey == nil {
		return false
	}
	leaf, err := x509.ParseCertificate(rawCerts[0])
	if err != nil {
		return false
	}
	pub, ok := leaf.PublicKey.(ed25519.PublicKey)
	if !ok {
		return false
	}
	mac := hmac.New(sha512.New, authKey)
	mac.Write(pub)
	return hmac.Equal(mac.Sum(nil), leaf.Signature)
}
