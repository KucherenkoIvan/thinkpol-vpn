//go:build !linux || android

package supervisor

import (
	"net"

	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

type Supervisor struct{}

func New(Options) (*Supervisor, error) { return nil, ErrUnsupported }

func (*Supervisor) SetSpaces([]Space) error       { return ErrUnsupported }
func (*Supervisor) SetListeners([]Listener) error { return ErrUnsupported }
func (*Supervisor) SetProgram(string, func() (net.Conn, error), string) {
}
func (*Supervisor) Listeners() []ListenerInfo             { return nil }
func (*Supervisor) Workers() []WorkerInfo                 { return nil }
func (*Supervisor) Output(netmap.SpaceID) []string        { return nil }
func (*Supervisor) Report(netmap.SpaceID) ([]byte, error) { return nil, ErrNoReport }
func (*Supervisor) TellProblems(netmap.SpaceID, []byte)   {}
func (*Supervisor) Close() error                          { return nil }
func (*Supervisor) Egress() EgressInfo                    { return EgressInfo{Err: EgressUnsupported} }

func ClearLeftovers(Options) ([]string, error) { return nil, nil }
