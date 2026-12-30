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
	askSize    = 32 + SealedSize
	answerSize = 256
)

var (
	errAsk    = errors.New("join: malformed ask")
	errAnswer = errors.New("join: malformed answer")
	// ErrWithdrawn is for the machine's program: the cause to cancel its asking with when its
	// user stops joining. No function here returns it.
	ErrWithdrawn = errors.New("join: withdrawn")
)

// Tag tells the server one machine from another, without telling it the machine's key. The
// server learns that only from the map.
type Tag [32]byte

// MachineTag is the tag of the machine with the WireGuard public key k, always the same one.
func MachineTag(k netmap.WireGuardKey) Tag {
	return sha256.Sum256(append([]byte("thinkpol-vpn join machine v1"), k[:]...))
}

// Ask is what a machine sends the server.
type Ask struct {
	Machine Tag
	Sealed  [SealedSize]byte // what [Request.Seal] returned; all zeros in a withdrawal
}

// Encode returns the ask's 544 bytes.
func (a Ask) Encode() []byte { return append(a.Machine[:], a.Sealed[:]...) }

// Withdrawal is the ask that takes a machine's join request back, until it is approved. The
// place stays that machine's: it alone may ask there again.
func Withdrawal(machine Tag) Ask { return Ask{Machine: machine} }

// Withdraws reports whether the ask is a [Withdrawal].
func (a Ask) Withdraws() bool { return a.Sealed == [SealedSize]byte{} }

// DecodeAsk is the server's end of [Ask.Encode]. It checks the size alone: only the admin app
// can tell what is in the sealed request.
func DecodeAsk(b []byte) (Ask, error) {
	if len(b) != askSize {
		return Ask{}, fmt.Errorf("%w: %d bytes", errAsk, len(b))
	}
	return Ask{Machine: Tag(b[:32]), Sealed: [SealedSize]byte(b[32:])}, nil
}

// Outcome is what the server says to an ask. Zero is none.
type Outcome uint8

const (
	// Kept: the join request waits for the admin. Ask again later.
	Kept Outcome = iota + 1
	// Used: another machine asked first, or has the place.
	Used
	// Approved: the machine is in the map, and the answer has an [Approval].
	Approved
	// Declined: the admin said no.
	Declined
	// Ended: the link's end date has passed.
	Ended
)

// String is the outcome's name in lowercase, such as "kept".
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

// Answer is what the server answers an [Ask] with.
type Answer struct {
	Outcome Outcome
	// Approval is set with Approved, and nil with every other outcome.
	Approval *Approval
}

// Approval is what the machine needs to open the tunnel to the server and fetch
// its first map there.
type Approval struct {
	Node netmap.NodeID // the machine's id in the space
	// IPv4 and IPv6 are the machine's addresses in the space, each with the length of the
	// space's network, such as 100.64.0.7/24.
	IPv4, IPv6 netip.Prefix
	Server     netmap.NodeID
	ServerKey  netmap.WireGuardKey
	// ServerAddresses are the server's addresses in the space, at least one.
	ServerAddresses []netip.Addr
	// SealedCredential is the secret that the machine connects to the server with from now
	// on, in place of the link's, as [SealCredential] sealed it.
	SealedCredential []byte
}

// SealCredential seals the machine's own secret to its WireGuard key, in an anonymous NaCl box.
// Whoever else has the join link can read an answer, and must not learn the secret from it.
func SealCredential(machine netmap.WireGuardKey, credential []byte) ([]byte, error) {
	return box.SealAnonymous(nil, credential, (*[32]byte)(&machine), rand.Reader)
}

// Credential opens SealedCredential with the private half of the key it was sealed to.
func (a Approval) Credential(machine netmap.WireGuardPrivateKey) ([]byte, error) {
	public := machine.Public()
	c, ok := box.OpenAnonymous(nil, a.SealedCredential, (*[32]byte)(&public), (*[32]byte)(&machine))
	if !ok {
		return nil, errAnswer
	}
	return c, nil
}

// Encode returns the answer's 256 bytes, or an error if the approval is too long for them. It
// doesn't check that the answer makes sense: [DecodeAnswer] refuses one with an unknown outcome,
// or with an approval where the outcome isn't [Approved].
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
	if len(b) >= answerSize {
		return nil, fmt.Errorf("%w: %d bytes", errAnswer, len(b))
	}
	return pad(b, answerSize), nil
}

// DecodeAnswer is the machine's end of [Answer.Encode]. It takes only an outcome it knows, and
// an approval only with every part, with addresses inside a space's range and the server's
// addresses in the same networks as the machine's.
func DecodeAnswer(b []byte) (Answer, error) {
	var pb joinv1.Answer
	if len(b) != answerSize {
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
