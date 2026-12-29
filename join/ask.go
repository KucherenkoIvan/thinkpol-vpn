package join

import (
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/netip"

	"golang.org/x/crypto/nacl/box"
	"google.golang.org/protobuf/proto"

	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
	joinv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/join/v1"
)

// Both are lengths WireGuard's data messages have: 32 bytes over a multiple of 16.
const (
	AskSize    = 32 + SealedSize
	AnswerSize = 256
)

var (
	errAsk    = errors.New("join: malformed ask")
	errAnswer = errors.New("join: malformed answer")
	// ErrWithdrawn is the cause that ends the asking of a machine whose member stopped joining.
	ErrWithdrawn = errors.New("join: withdrawn")
)

// Tag tells one machine from another at a place, without telling the server its
// key: the server has the key only once the map does.
type Tag [32]byte

func MachineTag(k netmap.WireGuardKey) Tag {
	return sha256.Sum256(append([]byte("thinkpol-vpn join machine v1"), k[:]...))
}

// Ask is what a machine sends the server.
type Ask struct {
	Machine Tag
	Sealed  [SealedSize]byte
}

func (a Ask) Encode() []byte { return append(a.Machine[:], a.Sealed[:]...) }

// Withdrawal is the ask of a machine whose join request is withdrawn. The place stays its own:
// it alone may ask there again.
func Withdrawal(machine Tag) Ask { return Ask{Machine: machine} }

func (a Ask) Withdraws() bool { return a.Sealed == [SealedSize]byte{} }

func DecodeAsk(b []byte) (Ask, error) {
	if len(b) != AskSize {
		return Ask{}, fmt.Errorf("%w: %d bytes", errAsk, len(b))
	}
	return Ask{Machine: Tag(b[:32]), Sealed: [SealedSize]byte(b[32:])}, nil
}

type Outcome uint8

const (
	// Kept: the join request waits for the admin.
	Kept Outcome = iota + 1
	// Used: another machine asked first, or has the place.
	Used
	Approved
	Declined
	// Ended: the link's end date has passed.
	Ended
)

func (o Outcome) String() string {
	switch o {
	case Kept:
		return "kept"
	case Used:
		return "used"
	case Approved:
		return "approved"
	case Declined:
		return "declined"
	case Ended:
		return "ended"
	}
	return fmt.Sprintf("Outcome(%d)", uint8(o))
}

type Answer struct {
	Outcome Outcome
	// Approval is set with Approved only.
	Approval *Approval
}

// Approval is what the machine needs to open the tunnel to the server and fetch
// its first map there.
type Approval struct {
	Node netmap.NodeID
	// IPv4 and IPv6 are the machine's addresses, with their networks' lengths.
	IPv4, IPv6 netip.Prefix
	Server     netmap.NodeID
	ServerKey  netmap.WireGuardKey
	// ServerAddresses are the server's overlay addresses.
	ServerAddresses []netip.Addr
	// SealedCredential is what SealCredential made of the secret that connects the
	// machine from now on, over the link's transport.
	SealedCredential []byte
}

// SealCredential keeps the machine's own secret from whoever else has the link, which
// is all it takes to read what passes at the place.
func SealCredential(machine netmap.WireGuardKey, credential []byte) ([]byte, error) {
	return box.SealAnonymous(nil, credential, (*[32]byte)(&machine), rand.Reader)
}

func (a Approval) Credential(machine netmap.WireGuardPrivateKey) ([]byte, error) {
	public := machine.Public()
	c, ok := box.OpenAnonymous(nil, a.SealedCredential, (*[32]byte)(&public), (*[32]byte)(&machine))
	if !ok {
		return nil, errAnswer
	}
	return c, nil
}

// Encode returns AnswerSize bytes.
func (a Answer) Encode() ([]byte, error) {
	pb := &joinv1.Answer{Outcome: joinv1.Outcome(a.Outcome)}
	if p := a.Approval; p != nil {
		pb.Approval = &joinv1.Approval{Node: p.Node[:], Server: p.Server[:], ServerWireguardPublicKey: p.ServerKey[:], SealedCredential: p.SealedCredential}
		var err4, err6 error
		pb.Approval.AddressV4, err4 = p.IPv4.MarshalBinary()
		pb.Approval.AddressV6, err6 = p.IPv6.MarshalBinary()
		if err := errors.Join(err4, err6); err != nil {
			return nil, err
		}
		for _, addr := range p.ServerAddresses {
			b, err := addr.MarshalBinary()
			if err != nil {
				return nil, err
			}
			pb.Approval.ServerAddresses = append(pb.Approval.ServerAddresses, b)
		}
	}
	b, err := proto.Marshal(pb)
	if err != nil {
		return nil, err
	}
	if len(b) >= AnswerSize {
		return nil, fmt.Errorf("%w: %d bytes", errAnswer, len(b))
	}
	return pad(b, AnswerSize), nil
}

// DecodeAnswer refuses an outcome it doesn't know.
func DecodeAnswer(b []byte) (Answer, error) {
	var pb joinv1.Answer
	if len(b) != AnswerSize {
		return Answer{}, fmt.Errorf("%w: %d bytes", errAnswer, len(b))
	}
	if b, ok := unpad(b); !ok || proto.Unmarshal(b, &pb) != nil {
		return Answer{}, errAnswer
	}
	o := pb.GetOutcome()
	if o < joinv1.Outcome(Kept) || o > joinv1.Outcome(Ended) || (o == joinv1.Outcome(Approved)) != (pb.GetApproval() != nil) {
		return Answer{}, errAnswer
	}
	a := Answer{Outcome: Outcome(o)}
	if pb.GetApproval() == nil {
		return a, nil
	}
	var err error
	a.Approval, err = approvalFromProto(pb.GetApproval())
	return a, err
}

func approvalFromProto(pb *joinv1.Approval) (*Approval, error) {
	p := Approval{SealedCredential: pb.GetSealedCredential()}
	if !fill(p.Node[:], pb.GetNode()) || !fill(p.Server[:], pb.GetServer()) || !fill(p.ServerKey[:], pb.GetServerWireguardPublicKey()) ||
		p.Node.IsZero() || p.Server.IsZero() || p.ServerKey.IsZero() || p.Node == p.Server ||
		p.IPv4.UnmarshalBinary(pb.GetAddressV4()) != nil || p.IPv6.UnmarshalBinary(pb.GetAddressV6()) != nil ||
		!netmap.IsOverlayIPv4(p.IPv4.Masked()) || !netmap.IsOverlayIPv6(p.IPv6.Masked()) {
		return nil, errAnswer
	}
	for _, b := range pb.GetServerAddresses() {
		var addr netip.Addr
		// Nothing but the space's own networks goes through the tunnel this opens.
		if addr.UnmarshalBinary(b) != nil || !p.IPv4.Masked().Contains(addr) && !p.IPv6.Masked().Contains(addr) {
			return nil, errAnswer
		}
		p.ServerAddresses = append(p.ServerAddresses, addr)
	}
	if len(p.ServerAddresses) == 0 {
		return nil, errAnswer
	}
	return &p, nil
}
