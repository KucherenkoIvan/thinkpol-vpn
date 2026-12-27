// Command labmeet stands in for a public Nostr relay (over TLS, with the camouflage
// site's certificate) and a public STUN server. It prints who comes to it.
package main

import (
	"encoding/binary"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/meeting/nostr/nostrtest"
)

func main() {
	nostr := flag.String("nostr", ":443", "the relay's address, TCP")
	stun := flag.String("stun", ":3478", "the STUN server's address, UDP")
	cert := flag.String("cert", "/etc/lab/camouflage/cert.pem", "the relay's certificate")
	key := flag.String("key", "/etc/lab/camouflage/key.pem", "its key")
	flag.Parse()

	c, err := net.ListenPacket("udp4", *stun)
	if err != nil {
		log.Fatal(err)
	}
	go serveSTUN(c.(*net.UDPConn))
	l, err := net.Listen("tcp4", *nostr)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("listening")
	relay := &nostrtest.Relay{}
	log.Fatal(http.ServeTLS(l, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { //nolint:gosec // the lab's own clients
		fmt.Println("nostr from", r.RemoteAddr)
		relay.ServeHTTP(w, r)
	}), *cert, *key))
}

// serveSTUN answers RFC 8489's binding requests with XOR-MAPPED-ADDRESS.
func serveSTUN(c *net.UDPConn) {
	b := make([]byte, 1500)
	for {
		n, from, err := c.ReadFromUDPAddrPort(b)
		if err != nil {
			log.Fatal(err)
		}
		if n < 20 || binary.BigEndian.Uint16(b) != 1 {
			continue
		}
		fmt.Println("stun from", from)
		ip := from.Addr().Unmap().As4()
		answer := append([]byte{1, 1, 0, 12}, b[4:20]...)
		answer = append(answer, 0, 0x20, 0, 8, 0, 1)
		answer = binary.BigEndian.AppendUint16(answer, from.Port()^0x2112)
		answer = binary.BigEndian.AppendUint32(answer, binary.BigEndian.Uint32(ip[:])^0x2112a442)
		_, _ = c.WriteToUDPAddrPort(answer, from)
	}
}
