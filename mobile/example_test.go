package mobile_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"

	"github.com/KucherenkoIvan/thinkpol-vpn/mobile"
)

// holder stands in for the app's VpnService.
type holder struct{}

func (holder) SetUp(string) (int, error)                 { return 0, errors.New("no VPN in an example") }
func (holder) TakeDown() error                           { return nil }
func (holder) Covers(int, []byte, int, []byte, int) bool { return false }
func (holder) SitesChanged()                             {}

// A new phone is in no space. The window can ask for the status and is refused a connection.
func Example() {
	dir, err := os.MkdirTemp("", "core")
	if err != nil {
		log.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	if dir, err = filepath.EvalSymlinks(dir); err != nil {
		log.Fatal(err)
	}
	core, err := mobile.NewCore(dir, "1.0", holder{})
	if err != nil {
		log.Fatal(err)
	}
	ended := make(chan error)
	go func() { ended <- core.Run() }()

	answer, err := core.Call("GetStatus", "{}")
	if err != nil {
		log.Fatal(err)
	}
	var got struct {
		Status struct{ AgentVersion, SpaceID string }
	}
	if err := json.Unmarshal([]byte(answer), &got); err != nil {
		log.Fatal(err)
	}
	fmt.Printf("version %s, space %q\n", got.Status.AgentVersion, got.Status.SpaceID)

	_, err = core.Call("Connect", "{}")
	var refusal struct{ Code string }
	if err := json.Unmarshal([]byte(err.Error()), &refusal); err != nil {
		log.Fatal(err)
	}
	fmt.Println(refusal.Code)

	core.Stop()
	fmt.Println(<-ended)
	// Output:
	// version 1.0, space ""
	// no_space
	// <nil>
}
