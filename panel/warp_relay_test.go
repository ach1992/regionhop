package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"sync/atomic"
	"testing"
	"time"
)

func relayPair(t *testing.T) (*net.TCPConn, *net.TCPConn) {
	t.Helper()
	l, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	a, err := net.DialTCP("tcp4", nil, l.Addr().(*net.TCPAddr))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close() })
	b, err := l.AcceptTCP()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { b.Close() })
	for _, c := range []*net.TCPConn{a, b} {
		c.SetDeadline(time.Now().Add(4 * time.Second))
	}
	return a, b
}
func TestRelayHalfClose(t *testing.T) {
	for _, stop := range []bool{false, true} {
		a, c := relayPair(t)
		b, z := relayPair(t)
		done := make(chan struct{})
		stopped := make(chan struct{})
		go func() {
			(&warpProcess{done: stopped}).relayWarp(c, io.MultiReader(bytes.NewBufferString("head"), c), b)
			close(done)
		}()
		z.Write([]byte("reply"))
		z.CloseWrite()
		if msg, err := io.ReadAll(a); err != nil || string(msg) != "reply" {
			t.Fatal(err, string(msg))
		}
		if stop {
			close(stopped)
		} else {
			time.Sleep(20 * time.Millisecond)
			a.Write([]byte("tail"))
			a.CloseWrite()
			if msg, err := io.ReadAll(z); err != nil || string(msg) != "headtail" {
				t.Fatal(err, string(msg))
			}
		}
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("relay did not finish")
		}
	}
}
func TestUDPAssociationCleanup(t *testing.T) {
	for _, reverse := range []bool{true, false} {
		a, c := relayPair(t)
		b, z := relayPair(t)
		local := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)}
		backend, err := net.ListenUDP("udp4", local)
		if err != nil {
			t.Fatal(err)
		}
		defer backend.Close()
		done := make(chan struct{})
		worker := &warpProcess{}
		go func() { defer close(done); defer c.Close(); defer b.Close(); worker.warpUDP(c, b, 1) }()
		a.Write(make([]byte, 6))
		if readN(z, 10) == nil {
			t.Fatal("no association")
		}
		z.Write(binary.BigEndian.AppendUint16([]byte{5, 0, 0, 1, 127, 0, 0, 1}, uint16(backend.LocalAddr().(*net.UDPAddr).Port)))
		resp := readN(a, 10)
		if resp == nil {
			t.Fatal("no address")
		}
		u, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: local.IP, Port: int(binary.BigEndian.Uint16(resp[8:]))})
		if err != nil {
			t.Fatal(err)
		}
		defer u.Close()
		pkt := []byte{0, 0, 0, 1, 127, 0, 0, 1, 0, 53, 1}
		u.Write(pkt)
		backend.SetReadDeadline(time.Now().Add(time.Second))
		_, sender, err := backend.ReadFromUDP(make([]byte, 100))
		if err != nil {
			t.Fatal(err)
		}
		backend.WriteToUDP(pkt, sender)
		u.SetDeadline(time.Now().Add(time.Second))
		if !bytes.Equal(readN(u, len(pkt)), pkt) {
			t.Fatal("return payload")
		}
		// Delivery to the socket can precede the receiver goroutine's increment.
		until := time.Now().Add(time.Second)
		for worker.received.Load() < uint64(len(pkt)) || worker.sent.Load() < uint64(len(pkt)) {
			if time.Now().After(until) {
				t.Fatal("missing UDP progress")
			}
			time.Sleep(time.Millisecond)
		}
		if reverse {
			backend.Close()
			u.Write(pkt)
		} else {
			a.Close()
		}
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("association leaked", reverse)
		}
	}
}

func TestRelayRetirementUnblocksSlowReader(t *testing.T) {
	a, c := relayPair(t)
	b, z := relayPair(t)
	a.SetReadBuffer(4096)
	c.SetWriteBuffer(4096)
	done := make(chan struct{})
	stopped := make(chan struct{})
	go func() { (&warpProcess{done: stopped}).relayWarp(c, c, b); close(done) }()
	sent := make(chan struct{})
	go func() { defer close(sent); io.CopyN(z, bytes.NewReader(make([]byte, 8<<20)), 8<<20) }()
	if readN(a, 1) == nil {
		t.Fatal("no data")
	}
	close(stopped)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("retirement blocked")
	}
	<-sent
}

// Exercise the kernel relay directly, with a final sparse write before EOF.
// A busy optimization pool must transparently leave the buffered relay usable.
func TestWarpBulkRelay(t *testing.T) {
	for _, busy := range []bool{false, true} {
		t.Run(fmt.Sprint(busy), func(t *testing.T) {
			if busy {
				for i := 0; i < cap(bulkPipes); i++ {
					bulkPipes <- struct{}{}
				}
				defer func() {
					for i := 0; i < cap(bulkPipes); i++ {
						<-bulkPipes
					}
				}()
			}
			a, c := relayPair(t)
			b, z := relayPair(t)
			var count atomic.Uint64
			finished := make(chan bool, 1)
			go func() {
				handled := spliceRelay(c, b, &count)
				if !handled {
					copyRelay(c, b, &count)
				}
				c.CloseWrite()
				finished <- handled
			}()
			payload := bytes.Repeat([]byte("0123456789abcdef"), 1<<16)
			go func() { z.Write(payload); z.Write([]byte("tail")) }()
			if !bytes.Equal(readN(a, len(payload)), payload) || string(readN(a, 4)) != "tail" {
				t.Fatal("corrupted or missing data")
			}
			until := time.Now().Add(time.Second)
			for count.Load() != uint64(len(payload)+4) {
				if time.Now().After(until) {
					t.Fatal("incomplete progress", count.Load())
				}
				time.Sleep(time.Millisecond)
			}
			z.CloseWrite()
			select {
			case used := <-finished:
				if busy && used {
					t.Fatal("pipe budget exceeded")
				}
				t.Logf("kernel=%v bytes=%d", used, count.Load())
			case <-time.After(2 * time.Second):
				t.Fatal("relay did not finish")
			}
		})
	}
}
func TestWarpBulkBlockedShutdown(t *testing.T) {
	a, c := relayPair(t)
	b, z := relayPair(t)
	a.SetReadBuffer(4096)
	c.SetWriteBuffer(4096)
	var n atomic.Uint64
	done := make(chan bool, 1)
	go func() {
		used := spliceRelay(c, b, &n)
		if !used {
			copyRelay(c, b, &n)
		}
		done <- used
	}()
	go func() { z.Write(make([]byte, 4<<20)) }()
	if readN(a, 1) == nil {
		t.Fatal("no relay progress")
	}
	c.Close()
	b.Close()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("blocked splice leaked")
	}
	if len(bulkPipes) != 0 {
		t.Fatal("pipe slot leaked")
	}
}
