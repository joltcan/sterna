package ptt

import (
	"bufio"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"
)

// rigctldKeyer keys the radio through hamlib's rigctld daemon.
//
// This is the most portable backend — it works on every platform hamlib
// supports and covers CAT PTT, which many modern radios prefer over a separate
// serial line. The cost is an extra process and a few milliseconds of latency
// per key, which matters for turnaround budgeting but not for correctness.
type rigctldKeyer struct {
	mu   sync.Mutex
	addr string
	conn net.Conn
	br   *bufio.Reader
}

func openRigctld(rest string) (Keyer, error) {
	addr := strings.TrimSpace(rest)
	if addr == "" {
		addr = "127.0.0.1:4532"
	}
	if !strings.Contains(addr, ":") {
		addr += ":4532"
	}
	k := &rigctldKeyer{addr: addr}
	// Connect eagerly so configuration errors surface at startup rather than on
	// the first transmission.
	if err := k.dial(); err != nil {
		return nil, err
	}
	return k, nil
}

func (k *rigctldKeyer) dial() error {
	conn, err := net.DialTimeout("tcp", k.addr, 3*time.Second)
	if err != nil {
		return fmt.Errorf("ptt: connecting to rigctld at %s: %w (is rigctld running?)", k.addr, err)
	}
	k.conn = conn
	k.br = bufio.NewReader(conn)
	return nil
}

// command sends one rigctl command and reads its reply. rigctld answers
// set-commands with "RPRT <code>", where 0 means success.
func (k *rigctldKeyer) command(cmd string) error {
	if k.conn == nil {
		if err := k.dial(); err != nil {
			return err
		}
	}
	_ = k.conn.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := fmt.Fprintf(k.conn, "%s\n", cmd); err != nil {
		k.reset()
		return fmt.Errorf("ptt: rigctld write: %w", err)
	}
	line, err := k.br.ReadString('\n')
	if err != nil {
		k.reset()
		return fmt.Errorf("ptt: rigctld read: %w", err)
	}
	line = strings.TrimSpace(line)
	if strings.HasPrefix(line, "RPRT ") && line != "RPRT 0" {
		return fmt.Errorf("ptt: rigctld refused %q: %s", cmd, line)
	}
	return nil
}

func (k *rigctldKeyer) reset() {
	if k.conn != nil {
		k.conn.Close()
		k.conn = nil
		k.br = nil
	}
}

func (k *rigctldKeyer) Key() error {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.command("T 1")
}

func (k *rigctldKeyer) Unkey() error {
	k.mu.Lock()
	defer k.mu.Unlock()
	err := k.command("T 0")
	if err != nil {
		// One retry on a fresh connection: releasing PTT is the one operation
		// we must not give up on after a transient network error.
		k.reset()
		if err2 := k.command("T 0"); err2 == nil {
			return nil
		}
	}
	return err
}

func (k *rigctldKeyer) Close() error {
	k.mu.Lock()
	defer k.mu.Unlock()
	_ = k.command("T 0")
	k.reset()
	return nil
}

func (k *rigctldKeyer) String() string {
	return fmt.Sprintf("rigctld %s", k.addr)
}
