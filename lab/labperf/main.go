// Command labperf is the lab's throughput meter, a small iperf. recv counts what arrives, send offers TCP streams or paced
// UDP datagrams, and each prints one line of key=value results. Lab use
// only.
package main

import (
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

func main() {
	log.SetFlags(0)
	log.SetPrefix("labperf: ")
	if len(os.Args) < 2 {
		log.Fatal("usage: labperf recv|send|offload [flags]")
	}
	fs := flag.NewFlagSet(os.Args[1], flag.ExitOnError)
	proto := fs.String("proto", "tcp", "tcp or udp")
	addr := fs.String("addr", "", "recv: address to listen on; send: address to send to")
	streams := fs.Int("P", 1, "TCP streams")
	dur := fs.Duration("t", 10*time.Second, "send: how long to send")
	rate := fs.Float64("rate", 5e6, "send udp: offered rate, bit/s")
	size := fs.Int("size", 1000, "send udp: datagram payload size")
	idle := fs.Duration("idle", 3*time.Second, "recv udp: quiet that ends the run")
	dev := fs.String("dev", "", "offload: the interface")
	set := fs.String("set", "", "offload: on or off (tso, gso, gro and sg); empty prints them")
	_ = fs.Parse(os.Args[2:])
	if os.Args[1] == "offload" {
		if err := offload(*dev, *set); err != nil {
			log.Fatalf("offload %s: %v", *dev, err)
		}
		return
	}
	var err error
	switch os.Args[1] + "/" + *proto {
	case "recv/tcp":
		err = recvTCP(*addr, *streams)
	case "recv/udp":
		err = recvUDP(*addr, *idle)
	case "send/tcp":
		err = sendTCP(*addr, *streams, *dur)
	case "send/udp":
		err = sendUDP(*addr, *rate, *size, *dur)
	default:
		err = fmt.Errorf("unknown mode %s -proto %s", os.Args[1], *proto)
	}
	if err != nil {
		log.Fatal(err)
	}
}

func mbps(n int64, d time.Duration) float64 {
	if d <= 0 {
		return 0
	}
	return float64(n) * 8 / d.Seconds() / 1e6
}

func recvTCP(addr string, streams int) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	fmt.Println("listening")
	var total atomic.Int64
	var mu sync.Mutex
	var first, last time.Time
	var wg sync.WaitGroup
	for range streams {
		c, err := ln.Accept()
		if err != nil {
			return err
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { _ = c.Close() }()
			buf := make([]byte, 64<<10)
			for {
				n, err := c.Read(buf)
				if n > 0 {
					now := time.Now()
					mu.Lock()
					if first.IsZero() {
						first = now
					}
					last = now
					mu.Unlock()
					total.Add(int64(n))
				}
				if err != nil {
					return
				}
			}
		}()
	}
	wg.Wait()
	n := total.Load()
	fmt.Printf("result bytes=%d secs=%.2f mbps=%.2f\n", n, last.Sub(first).Seconds(), mbps(n, last.Sub(first)))
	return nil
}

func sendTCP(addr string, streams int, d time.Duration) error {
	var total atomic.Int64
	var retrans atomic.Int64
	var wg sync.WaitGroup
	errs := make(chan error, streams)
	start := time.Now()
	for range streams {
		c, err := net.Dial("tcp", addr)
		if err != nil {
			return err
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			buf := make([]byte, 128<<10)
			deadline := start.Add(d)
			for time.Now().Before(deadline) {
				n, err := c.Write(buf)
				total.Add(int64(n))
				if err != nil {
					errs <- err
					break
				}
			}
			retrans.Add(int64(totalRetrans(c)))
			_ = c.Close()
		}()
	}
	wg.Wait()
	close(errs)
	if err := <-errs; err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	fmt.Printf("result sent=%d retrans=%d\n", total.Load(), retrans.Load())
	return nil
}

// A UDP datagram starts with its seq; one with seq ^0 ends the run.
const finSeq = ^uint64(0)

func recvUDP(addr string, idle time.Duration) error {
	c, err := net.ListenPacket("udp", addr)
	if err != nil {
		return err
	}
	fmt.Println("listening")
	buf := make([]byte, 65536)
	var got, bytes int64
	var maxSeq uint64
	var first, last time.Time
	for {
		_ = c.SetReadDeadline(time.Now().Add(idle))
		if first.IsZero() {
			_ = c.SetReadDeadline(time.Now().Add(time.Minute))
		}
		n, _, err := c.ReadFrom(buf)
		if err != nil {
			break
		}
		if n < 8 {
			continue
		}
		seq := binary.BigEndian.Uint64(buf)
		if seq == finSeq {
			break
		}
		now := time.Now()
		if first.IsZero() {
			first = now
		}
		last = now
		got++
		bytes += int64(n)
		maxSeq = max(maxSeq, seq)
	}
	sent := int64(maxSeq) + 1
	loss := 0.0
	if got > 0 {
		loss = 100 * float64(sent-got) / float64(sent)
	}
	fmt.Printf("result got=%d sent>=%d loss=%.1f%% mbps=%.2f\n", got, sent, loss, mbps(bytes, last.Sub(first)))
	return nil
}

func sendUDP(addr string, rate float64, size int, d time.Duration) error {
	c, err := net.Dial("udp", addr)
	if err != nil {
		return err
	}
	buf := make([]byte, size)
	start := time.Now()
	var seq uint64
	var sendErrs int
	for {
		elapsed := time.Since(start)
		if elapsed >= d {
			break
		}
		owed := uint64(rate*elapsed.Seconds()/8/float64(size)) + 1
		for ; seq < owed; seq++ {
			binary.BigEndian.PutUint64(buf, seq)
			if _, err := c.Write(buf); err != nil {
				sendErrs++
			}
		}
		time.Sleep(time.Millisecond)
	}
	time.Sleep(500 * time.Millisecond)
	binary.BigEndian.PutUint64(buf, finSeq)
	for range 3 {
		_, _ = c.Write(buf[:8])
		time.Sleep(100 * time.Millisecond)
	}
	fmt.Printf("result sent=%d senderrs=%d\n", seq, sendErrs)
	return nil
}
