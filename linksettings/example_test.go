package linksettings_test

import (
	"errors"
	"fmt"
	"log"
	"net/netip"

	"google.golang.org/protobuf/proto"

	"github.com/KucherenkoIvan/thinkpol-vpn/linksettings"
	transportv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/transport/v1"
)

// The dialing end of a reality link. The key is the listener's: here the base point of X25519.
func ExampleParseRealityDial() {
	key := make([]byte, linksettings.KeySize)
	key[0] = 9
	settings, err := proto.Marshal(&transportv1.RealityDialSettings{ServerName: "www.example.net", PublicKey: key})
	if err != nil {
		log.Fatal(err)
	}
	shortID := []byte{1, 2, 3, 4, 5, 6, 7, 8}

	d, err := linksettings.ParseRealityDial("192.0.2.1:443", shortID, settings)
	fmt.Println(d.Endpoint, d.ServerName, err)

	_, err = linksettings.ParseRealityDial("192.0.2.1:443", shortID[:4], settings)
	fmt.Println(errors.Is(err, linksettings.ErrReality), err)
	// Output:
	// 192.0.2.1:443 www.example.net <nil>
	// true reality: unusable settings: a short id is 4 bytes, not 8
}

func ExampleParseP2PDial() {
	secret := make([]byte, linksettings.MinSecretSize) // random in life
	peer, err := linksettings.ParseP2PDial("", secret, linksettings.P2PSettings(netip.MustParseAddr("100.64.0.7")))
	fmt.Println(peer, err)
	// Output: 100.64.0.7 <nil>
}

func ExampleOverlayMTU() {
	fmt.Println(linksettings.OverlayMTU(linksettings.UDP, 0))
	fmt.Println(linksettings.OverlayMTU(linksettings.UDP, 1500))
	fmt.Println(linksettings.OverlayMTU(linksettings.Reality, 1500))
	// Output:
	// 1280
	// 1320
	// 1370
}
