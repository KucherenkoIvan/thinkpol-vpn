package join_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"log"
	"net/netip"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/join"
	"github.com/KucherenkoIvan/thinkpol-vpn/linksettings"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// A machine asks to join, as each of the three programs sees it. In life the link goes by a
// chat, and the ask and the answer over a connection of the callers'.
func Example() {
	// The admin app makes a link.
	signing, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		log.Fatal(err)
	}
	secret := make([]byte, linksettings.MinSecretSize)
	_, _ = rand.Read(secret)
	app := netmap.GenerateNodeKey()
	text, err := join.Link{
		Server:     netmap.Endpoint{Transport: linksettings.UDP, Address: netip.MustParseAddrPort("192.0.2.1:51820"), Credential: secret},
		Space:      netmap.NewSpaceID(),
		SigningKey: signing,
		Admin:      app.Public(),
		Until:      time.Now().Add(24 * time.Hour),
	}.Encode()
	if err != nil {
		log.Fatal(err)
	}

	// The machine reads it and asks.
	link, err := join.ParseLink(text)
	if err != nil {
		log.Fatal(err)
	}
	wireGuard, mapKey := netmap.GenerateWireGuardKey().Public(), netmap.GenerateNodeKey().Public()
	sealed, err := join.Request{WireGuardKey: wireGuard, MapKey: mapKey, Host: "laptop", LAN: true}.Seal(link.Admin)
	if err != nil {
		log.Fatal(err)
	}
	sent := join.Ask{Machine: join.MachineTag(wireGuard), Sealed: [join.SealedSize]byte(sealed)}.Encode()
	machineCode := join.Code(link.Space, link.Server.Credential, wireGuard, mapKey)

	// The server passes the request on and answers.
	ask, err := join.DecodeAsk(sent)
	if err != nil {
		log.Fatal(err)
	}
	reply, err := join.Answer{Outcome: join.Kept}.Encode()
	if err != nil {
		log.Fatal(err)
	}

	// The admin app opens it.
	request, err := join.OpenRequest(app, ask.Sealed[:])
	if err != nil {
		log.Fatal(err)
	}
	adminCode := join.Code(link.Space, secret, request.WireGuardKey, request.MapKey)
	fmt.Println(request.Host, "asks to join; the codes are the same:", adminCode == machineCode)

	// The machine reads the answer.
	answer, err := join.DecodeAnswer(reply)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("the request is", answer.Outcome)
	// Output:
	// laptop asks to join; the codes are the same: true
	// the request is kept
}
