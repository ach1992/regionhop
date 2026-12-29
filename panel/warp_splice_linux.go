package main

import (
	"net"
	"runtime"
	"sync/atomic"
	"syscall"
)

// Each splice direction needs two descriptors. Reserve the optimization
// for bulk flows and bound its extra pipes independently of client count.
// Other transfers continue immediately on the normal buffered path.
var bulkPipes = make(chan struct{}, runtime.GOMAXPROCS(0))

// io.Copy on TCP sockets reports progress only at EOF or a byte limit.
// Count each completed kernel write instead. RawConn integrates nonblocking
// sockets with Go's deadlines, cancellation through Close, and descriptor
// lifetime. A read may fall back only when the pipe is empty.
func spliceRelay(dst, src *net.TCPConn, counter *atomic.Uint64) bool {
	select {
	case bulkPipes <- struct{}{}:
		defer func() { <-bulkPipes }()
	default:
		return false
	}
	r, err := src.SyscallConn()
	if err != nil {
		return false
	}
	w, err := dst.SyscallConn()
	if err != nil {
		return false
	}
	var pipe [2]int
	if syscall.Pipe2(pipe[:], syscall.O_NONBLOCK|syscall.O_CLOEXEC) != nil {
		return false
	}
	defer syscall.Close(pipe[0])
	defer syscall.Close(pipe[1])
	const nonblock = 2 // SPLICE_F_NONBLOCK
	var pending int
	var e error
	read := func(fd uintptr) bool {
		for {
			n, err := syscall.Splice(int(fd), nil, pipe[1], nil, 1<<20, nonblock)
			if err == syscall.EINTR {
				continue
			}
			pending, e = int(n), err
			return err != syscall.EAGAIN
		}
	}
	write := func(fd uintptr) bool {
		for pending > 0 {
			n, err := syscall.Splice(pipe[0], nil, int(fd), nil, pending, nonblock)
			if err == syscall.EINTR {
				continue
			}
			if err == syscall.EAGAIN {
				return false
			}
			if err != nil || n <= 0 {
				return true
			}
			pending -= int(n)
			counter.Add(uint64(n))
		}
		return true
	}
	for {
		if r.Read(read) != nil {
			return true
		}
		if e != nil {
			return e != syscall.EINVAL && e != syscall.ENOSYS && e != syscall.EPERM && e != syscall.EOPNOTSUPP
		}
		if pending == 0 || w.Write(write) != nil || pending != 0 {
			return true
		}
	}
}
