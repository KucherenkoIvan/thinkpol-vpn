// Bad is a transport plugin that does wrong what the name it is run under says.
package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	pluginv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/plugin/v1"
	"github.com/KucherenkoIvan/thinkpol-vpn/transportplugin"
)

func main() {
	name := filepath.Base(os.Args[0])
	switch name {
	case "exits":
		os.Exit(3)
	case "never-starts":
		_, _ = io.Copy(io.Discard, os.Stdin)
		os.Exit(0)
	case "talks":
		fmt.Println("hello")
		time.Sleep(time.Hour)
	case "serves-tcp":
		fmt.Println("1|1|tcp|127.0.0.1:9|grpc")
		time.Sleep(time.Hour)
	case "other-version":
		fmt.Println("1|2|unix|/nowhere|grpc")
		time.Sleep(time.Hour)
	case "leaves":
		// A process of its own session that outlives its parent.
		c := exec.Command("sleep", "3600")
		c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := c.Start(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
	transportplugin.Serve(bad{name: name})
}

type bad struct {
	pluginv1.UnimplementedTransportServiceServer
	name string
}

func (b bad) Describe(context.Context, *pluginv1.DescribeRequest) (*pluginv1.DescribeResponse, error) {
	if b.name == "freezes" {
		_ = syscall.Kill(os.Getpid(), syscall.SIGSTOP)
		select {} // the first of a PID namespace can't stop itself
	}
	return &pluginv1.DescribeResponse{Name: b.name}, nil
}

func (b bad) Link(stream pluginv1.TransportService_LinkServer) error {
	first, err := stream.Recv()
	if err != nil {
		return err
	}
	if err := stream.Send(&pluginv1.LinkResponse{}); err != nil {
		return err
	}
	switch b.name {
	case "says-goodbye":
		<-stream.Context().Done()
		time.Sleep(200 * time.Millisecond)
		return os.WriteFile(string(first.GetDial().GetSettings()), nil, 0o600)
	case "loops":
		for range 8 {
			go func() {
				for { //nolint:staticcheck // it spins on purpose
				}
			}()
		}
	case "floods":
		go func() {
			for {
				fmt.Fprintln(os.Stderr, string(bytes.Repeat([]byte("noise "), 1000)))
			}
		}()
		packets := make([][]byte, 30)
		for i := range packets {
			packets[i] = make([]byte, 8192)
		}
		for {
			if err := stream.Send(&pluginv1.LinkResponse{Packets: packets}); err != nil {
				return err
			}
		}
	case "grows":
		var held [][]byte
		for {
			held = append(held, bytes.Repeat([]byte{1}, 16<<20))
			if len(held) == 1<<20 {
				return errors.New("never")
			}
		}
	}
	for {
		if _, err := stream.Recv(); errors.Is(err, io.EOF) {
			return nil
		} else if err != nil {
			return err
		}
		if b.name == "crashes" {
			go func() { panic("the roof fell in") }()
		}
	}
}
