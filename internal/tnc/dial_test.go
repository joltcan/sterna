package tnc

import (
	"errors"
	"fmt"
	"net"
	"os"
	"runtime"
	"syscall"
	"testing"
	"time"
)

// wsaENOBUFS is what Windows answers a bind it finds no room for. The syscall
// package does not name it.
const wsaENOBUFS = syscall.Errno(10055)

// dialLoopback is net.Dial to a server of this package's tests, tried again
// where Windows had no local port to give the client.
//
// Go binds a client's socket before it connects it on Windows, and on a
// hosted runner on 2027-01-01 that bind failed once with WSAENOBUFS, against
// a server holding port 65533, and the tests after it connected at once. It
// says nothing of the server: no connection had been tried. Only that error
// is waited out. A refused connection is a fault and is returned at once, for
// the reason dialCmd gives.
func dialLoopback(addr string) (net.Conn, error) {
	return retryNoLocalPort(func() (net.Conn, error) { return net.Dial("tcp", addr) })
}

func retryNoLocalPort(dial func() (net.Conn, error)) (net.Conn, error) {
	for attempt := 1; ; attempt++ {
		c, err := dial()
		if err == nil || attempt == 20 || !noLocalPort(err, runtime.GOOS) {
			return c, err
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// noLocalPort reports whether a dial failed in the client's own bind for want
// of a port. The number means something else, or nothing, off Windows.
func noLocalPort(err error, goos string) bool {
	var call *os.SyscallError
	return goos == "windows" && errors.As(err, &call) && call.Syscall == "bind" && errors.Is(call.Err, wsaENOBUFS)
}

func TestOnlyAClientWithoutALocalPortDialsAgain(t *testing.T) {
	failed := func(call string, errno syscall.Errno) error {
		return &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError(call, errno)}
	}
	for _, tc := range []struct {
		name string
		err  error
		goos string
		want bool
	}{
		{"no local port", failed("bind", wsaENOBUFS), "windows", true},
		{"no local port, wrapped", fmt.Errorf("dialling: %w", failed("bind", wsaENOBUFS)), "windows", true},
		{"no room in the connect itself", failed("connectex", wsaENOBUFS), "windows", false},
		{"refused", failed("connectex", syscall.ECONNREFUSED), "windows", false},
		{"the same number elsewhere", failed("bind", wsaENOBUFS), "linux", false},
	} {
		if got := noLocalPort(tc.err, tc.goos); got != tc.want {
			t.Errorf("%s: dialled again %v, want %v", tc.name, got, tc.want)
		}
	}

	tries := 0
	if _, err := retryNoLocalPort(func() (net.Conn, error) {
		tries++
		return nil, failed("connect", syscall.ECONNREFUSED)
	}); err == nil || tries != 1 {
		t.Errorf("a refused connection was tried %d times and gave %v; want one try and its error", tries, err)
	}
}
