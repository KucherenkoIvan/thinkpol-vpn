package telemetry_test

import (
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
	"github.com/KucherenkoIvan/thinkpol-vpn/telemetry"
)

// A server reports, and the admin app reads it.
func Example() {
	app := netmap.GenerateNodeKey() // the app's; the server has its public half
	server, neighbor := netmap.NewNodeID(), netmap.NewNodeID()

	sealed, err := telemetry.Record{
		Node:     server,
		At:       time.Now(),
		Links:    []telemetry.Link{{Neighbor: neighbor, State: telemetry.Down, LastFailure: "no_answer"}},
		Problems: []string{"no_link_up"},
	}.Seal(app.Public())
	if err != nil {
		log.Fatal(err)
	}

	record, err := telemetry.Open(app, server, sealed)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(record.Problems, record.Links[0].State == telemetry.Down, record.Links[0].LastFailure)

	// Another node can't hand it over as its own.
	_, err = telemetry.Open(app, neighbor, sealed)
	fmt.Println(errors.Is(err, telemetry.ErrRecord))
	// Output:
	// [no_link_up] true no_answer
	// true
}
