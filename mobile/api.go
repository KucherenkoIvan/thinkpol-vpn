package mobile

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/backoff"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	"github.com/KucherenkoIvan/go-kernel/grpckit"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/localapi"
	localapiv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/localapi/v1"
)

// The window speaks the local API through here: any method of LocalService by its name, its
// messages in proto3's JSON. A call waits for the node to serve the API.

func dialAPI(socket string) (*grpc.ClientConn, error) {
	return grpckit.Connect("passthrough:///localhost",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, "unix", socket)
		}),
		grpc.WithDefaultCallOptions(grpc.WaitForReady(true)),
		// The socket is there some moments after the process.
		grpc.WithConnectParams(grpc.ConnectParams{Backoff: backoff.Config{BaseDelay: 50 * time.Millisecond, Multiplier: 1.6, MaxDelay: time.Second}, MinConnectTimeout: time.Second}))
}

// Call calls a method of LocalService that has one answer, such as "GetStatus", with its request as
// JSON ("{}" for an empty one), and returns the answer as JSON. It waits until the core serves the
// API, so call it from a thread that may wait.
//
// The error's text is a JSON object: code is what the core refused with, such as "no_space", or
// "failed" for everything else, details is a map of strings with what else the refusal says, and
// message is a text for the log.
func (c *Core) Call(method, request string) (string, error) {
	m, in, err := parse(method, request, false)
	if err != nil {
		return "", asJSON(err)
	}
	out, err := newMessage(m.Output())
	if err != nil {
		return "", asJSON(err)
	}
	if err := c.api.Invoke(c.ctx, path(m), in, out); err != nil {
		return "", asJSON(err)
	}
	b, err := protojson.Marshal(out)
	return string(b), asJSON(err)
}

// Sink gets what a stream sends. The app implements it.
type Sink interface {
	// Next gets one message, as JSON. The next one waits until it returns.
	Next(message string)
	// End is called once, after the last message. err is as the error of [Core.Call], and empty
	// for a stream that just ended: it was stopped, or the node stopped, joined or left a
	// space. Then watch again.
	End(err string)
}

// Stream is a call of [Core.Watch] that goes on.
type Stream struct{ stop context.CancelFunc }

// Stop ends the stream. Its [Sink] still gets End.
func (s *Stream) Stop() { s.stop() }

// Watch calls a method of LocalService that sends many answers, such as "WatchStatus", and returns
// at once. to gets them until the stream ends. The error is as [Core.Call]'s, and only for a method
// or a request that there isn't: everything later comes to the Sink's End.
func (c *Core) Watch(method, request string, to Sink) (*Stream, error) {
	m, in, err := parse(method, request, true)
	if err != nil {
		return nil, asJSON(err)
	}
	ctx, stop := context.WithCancel(c.ctx)
	go func() {
		defer stop()
		err := asJSON(c.follow(ctx, m, in, to))
		switch {
		case ctx.Err() != nil || err == nil:
			to.End("")
		default:
			to.End(err.Error())
		}
	}()
	return &Stream{stop}, nil
}

func (c *Core) follow(ctx context.Context, m protoreflect.MethodDescriptor, in proto.Message, to Sink) error {
	s, err := c.api.NewStream(ctx, &grpc.StreamDesc{ServerStreams: true}, path(m))
	if err == nil {
		err = s.SendMsg(in)
	}
	if err == nil {
		err = s.CloseSend()
	}
	for err == nil {
		var out proto.Message
		if out, err = newMessage(m.Output()); err != nil {
			break
		}
		if err = s.RecvMsg(out); err != nil {
			break
		}
		var b []byte
		if b, err = protojson.Marshal(out); err == nil {
			to.Next(string(b))
		}
	}
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

func parse(method, request string, stream bool) (protoreflect.MethodDescriptor, proto.Message, error) {
	m := localapiv1.File_thinkpol_localapi_v1_localapi_proto.Services().ByName("LocalService").Methods().ByName(protoreflect.Name(method))
	if m == nil || m.IsStreamingServer() != stream {
		return nil, nil, fmt.Errorf("the local API has no such method: %s", method)
	}
	in, err := newMessage(m.Input())
	if err != nil {
		return nil, nil, err
	}
	return m, in, protojson.Unmarshal([]byte(request), in)
}

func newMessage(d protoreflect.MessageDescriptor) (proto.Message, error) {
	t, err := protoregistry.GlobalTypes.FindMessageByName(d.FullName())
	if err != nil {
		return nil, err
	}
	return t.New().Interface(), nil
}

func path(m protoreflect.MethodDescriptor) string {
	return fmt.Sprintf("/%s/%s", m.Parent().FullName(), m.Name())
}

func asJSON(err error) error {
	if err == nil {
		return nil
	}
	r := localapi.RefusalIn(err)
	b, jerr := json.Marshal(struct {
		Code    string            `json:"code"`
		Details map[string]string `json:"details"`
		Message string            `json:"message"`
	}{cmp.Or(r.Code, "failed"), r.Details, err.Error()})
	if jerr != nil {
		return err
	}
	return errors.New(string(b))
}
