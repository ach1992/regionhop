package main

import (
	"net"
	"syscall"
	"testing"
)

type transientListener struct {
	net.Listener
	conn  net.Conn
	calls int
}

func (l *transientListener) Accept() (net.Conn, error) {
	l.calls++
	switch l.calls {
	case 1:
		return nil, &net.OpError{Op: "accept", Net: "tcp", Err: syscall.EMFILE}
	case 2:
		return l.conn, nil
	default:
		return nil, net.ErrClosed
	}
}

func TestMixedRetriesTransientAccept(t *testing.T) {
	c, peer := net.Pipe()
	defer c.Close()
	defer peer.Close()
	ln := &transientListener{conn: c}
	if got, err := acceptMixed(ln); got != c || err != nil || ln.calls != 2 {
		t.Fatal(ln.calls, err)
	}
	if got, err := acceptMixed(ln); got != nil || err != net.ErrClosed || ln.calls != 3 {
		t.Fatal(ln.calls, err)
	}
}
