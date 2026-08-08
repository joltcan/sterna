// Package tnc speaks the de-facto TNC-over-TCP dialect that Winlink Express,
// Pat, BPQ32 and VarAC already use to drive a soundcard modem.
//
// Those clients contain no modem code at all: they open a command socket and a
// data socket, exchange short plain-text commands, and stream session data.
// Implementing the same dialect is what lets an entirely different waveform
// inherit the existing client ecosystem without asking anyone to patch
// anything. The dialect is a compatibility interface, not a disguise — see the
// VERSION handling below and docs/TNC.md.
//
// Security note: the command socket can key a transmitter and set the station
// callsign, so it binds to the loopback interface unless explicitly told
// otherwise. Exposing it to a network without authentication would let anyone
// transmit under the operator's licence.
package tnc

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"sterna/internal/arq"
)

// Config configures the host interface.
type Config struct {
	// Bind is the address the listeners bind to. Defaults to 127.0.0.1.
	Bind string
	// CommandPort is the control socket; DataPort carries session data and is
	// conventionally CommandPort+1.
	CommandPort int
	DataPort    int
	// Version is reported to clients. It deliberately identifies this software
	// by name so that no operator or directory can mistake it for another mode.
	Version string
	// Monitor mirrors the radio's monitor-only interlock. Commands that would
	// require transmitting are refused outright, so a client is told plainly
	// rather than watching a session fail to establish.
	Monitor bool
	// Bandwidth is the token reported in CONNECTED: NARROW or WIDE. It must
	// describe the waveform that is actually on the air, so cmd/sterna reads
	// it from the modem rather than from the operator's flag — a token that
	// disagrees with the transmission files this station upstream as something
	// it is not. Empty means NARROW, which is the modem's own default and the
	// right answer for any waveform that has no wide profile at all.
	Bandwidth string
}

// DefaultConfig returns the conventional ports, bound to loopback.
func DefaultConfig() Config {
	return Config{Bind: "127.0.0.1", CommandPort: 8300, DataPort: 8301, Version: "sterna 0.1.0"}
}

// Session is the part of the link layer this server drives. Taking an interface
// rather than the concrete type keeps the host protocol testable without a
// radio, which is most of what makes this layer reviewable.
type Session interface {
	SetCallsigns(mycall string, aliases ...string) error
	SetListen(on bool)
	Connect(dst string) error
	Disconnect() error
	Abort() error
	Send(data []byte) error
	Outbound() int
	State() arq.State
	Events() <-chan arq.Event
}

// Server exposes a Session over the TNC dialect.
type Server struct {
	cfg  Config
	sess Session
	log  *slog.Logger

	mu       sync.Mutex
	cmdConn  net.Conn
	dataConn net.Conn
	mycall   string
	listen   bool
	lastBuf  int
	// bandwidth is the token reported in CONNECTED. VARA *HF* names bandwidths
	// numerically (500/2300/2750); VARA *FM* names them NARROW and WIDE. This
	// is an FM modem, so it must use the words: BPQ32 maps the token onto
	// Winlink CMS mode numbers, and reporting "2300" from an FM station
	// mis-classifies it upstream. A node filed under the wrong mode is worse
	// off than one that is not listed at all.
	//
	// It is fixed at construction from Config.Bandwidth and a client cannot
	// move it. It used to be whatever the last BWnnnn command asked for, which
	// was defensible only while the waveform offered no choice: now that it
	// does, a client sending BW2750 at a station transmitting 2.3 kHz would
	// have advertised WIDE to BPQ32 and the CMS. Asking does not widen a
	// radio.
	bandwidth string
}

// New creates a server bound to a session.
func New(cfg Config, sess Session, logger *slog.Logger) *Server {
	if cfg.Bind == "" {
		cfg.Bind = "127.0.0.1"
	}
	if cfg.CommandPort == 0 {
		cfg.CommandPort = 8300
	}
	if cfg.DataPort == 0 {
		cfg.DataPort = cfg.CommandPort + 1
	}
	bw := cfg.Bandwidth
	if bw != bwNarrow && bw != bwWide {
		// An unset or unrecognised token means narrow. Narrow is the modem's
		// default profile and the only one that fits every band plan, so it is
		// also the safe thing to advertise when in doubt: a station filed as
		// narrow that is in fact narrow is correct, and one filed as wide that
		// is not is a fault upstream.
		bw = bwNarrow
	}
	return &Server{cfg: cfg, sess: sess, log: logger, bandwidth: bw, lastBuf: -1}
}

// Run serves until ctx is cancelled.
func (s *Server) Run(ctx context.Context) error {
	cmdLn, err := net.Listen("tcp", fmt.Sprintf("%s:%d", s.cfg.Bind, s.cfg.CommandPort))
	if err != nil {
		return fmt.Errorf("tnc: command port: %w", err)
	}
	defer cmdLn.Close()
	dataLn, err := net.Listen("tcp", fmt.Sprintf("%s:%d", s.cfg.Bind, s.cfg.DataPort))
	if err != nil {
		return fmt.Errorf("tnc: data port: %w", err)
	}
	defer dataLn.Close()

	s.log.Info("host interface ready",
		"command", cmdLn.Addr().String(), "data", dataLn.Addr().String())
	if s.cfg.Bind != "127.0.0.1" && s.cfg.Bind != "localhost" && s.cfg.Bind != "::1" {
		s.log.Warn("command port is reachable beyond this machine; anyone who can "+
			"reach it can transmit under your callsign", "bind", s.cfg.Bind)
	}

	go s.acceptLoop(ctx, cmdLn, s.serveCommand)
	go s.acceptLoop(ctx, dataLn, s.serveData)
	go s.pumpEvents(ctx)

	<-ctx.Done()
	return nil
}

// The two bandwidth tokens an FM station may report. VARA FM uses these words
// where VARA HF uses a number of hertz.
const (
	bwNarrow = "NARROW"
	bwWide   = "WIDE"
)

// fmBandwidth maps an HF-style bandwidth in hertz onto the FM vocabulary.
// Anything at or below the widest narrow-profile channel is NARROW; the split
// is at 2750 because that is the largest bandwidth VARA HF names, and a client
// asking for more than a voice channel is asking for the data-port profile.
func fmBandwidth(hz int) string {
	if hz > 2750 {
		return bwWide
	}
	return bwNarrow
}

// tuneKeepAlive asks the kernel to notice a peer that vanished without closing
// the connection — a crashed client, a pulled cable, a dropped Wi-Fi arq.
//
// This matters more than it looks. Without it, such a connection stays open
// forever from our side, and on the modem this dialect was modelled on that is
// exactly the failure that leaves the host interface occupied so no other
// client can connect. An application-level idle timeout would be the wrong fix:
// a gateway sitting in LISTEN sends nothing for hours and is perfectly healthy.
func tuneKeepAlive(conn net.Conn, log *slog.Logger) {
	tcp, ok := conn.(*net.TCPConn)
	if !ok {
		return
	}
	if err := tcp.SetKeepAliveConfig(net.KeepAliveConfig{
		Enable:   true,
		Idle:     30 * time.Second,
		Interval: 10 * time.Second,
		Count:    3,
	}); err != nil {
		log.Debug("could not configure TCP keepalive", "err", err)
	}
}

func (s *Server) acceptLoop(ctx context.Context, ln net.Listener, handle func(context.Context, net.Conn)) {
	go func() { <-ctx.Done(); ln.Close() }()
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go handle(ctx, conn)
	}
}

// serveCommand handles the control socket. One client at a time, matching how
// the clients themselves behave.
func (s *Server) serveCommand(ctx context.Context, conn net.Conn) {
	tuneKeepAlive(conn, s.log)
	s.mu.Lock()
	prev := s.cmdConn
	s.cmdConn = conn
	// Reset the BUFFER de-duplication latch: a reconnecting client has never
	// seen a BUFFER value, and clients block waiting for one before they will
	// send or finish sending data.
	s.lastBuf = -1
	s.mu.Unlock()

	if prev != nil {
		// Last connection wins. A client that died without closing its socket
		// must never be able to lock the modem out permanently, which is the
		// stale-connection failure this dialect is prone to.
		s.log.Warn("displacing the previous command client", "previous", prev.RemoteAddr(), "new", conn.RemoteAddr())
		prev.Close()
	}
	s.log.Info("client connected to command port", "peer", conn.RemoteAddr())

	defer func() {
		s.mu.Lock()
		ours := s.cmdConn == conn
		if ours {
			s.cmdConn = nil
		}
		s.mu.Unlock()
		conn.Close()
		if ours {
			// Only clean up if we were still the active client; otherwise a
			// newer connection has already taken over and owns the state.
			s.hostGone()
		}
	}()

	// Commands are carriage-return terminated. Tolerate LF too: some clients
	// and every human with a telnet session send it.
	r := bufio.NewReader(conn)
	for {
		line, err := readCommandLine(r)
		if err != nil {
			return
		}
		cmd := strings.TrimSpace(line)
		if cmd == "" {
			continue
		}
		s.log.Debug("command", "line", cmd)
		s.handleCommand(ctx, cmd)
	}
}

// readCommandLine reads one command, ended by <CR> or <LF>. The dialect
// terminates with <CR>, so reading to '\r' alone would be faithful — and
// would hang forever on the LF-only lines nc and raw telnet produce,
// silently swallowing every command, which to the operator looks like a
// dead modem rather than a framing mismatch. Accepting either terminator is
// unambiguous: commands never contain either byte. The empty-line skip in
// the caller absorbs the second half of a CRLF pair.
func readCommandLine(r *bufio.Reader) (string, error) {
	var sb strings.Builder
	for {
		b, err := r.ReadByte()
		if err != nil {
			return "", err
		}
		if b == '\r' || b == '\n' {
			return sb.String(), nil
		}
		sb.WriteByte(b)
	}
}

func (s *Server) handleCommand(_ context.Context, line string) {
	fields := strings.Fields(line)
	if len(fields) == 0 {
		return
	}
	verb := strings.ToUpper(fields[0])
	args := fields[1:]

	switch verb {
	case "MYCALL":
		// Clients register several callsigns — a node callsign plus one per
		// application — and route an inbound session by which one was called.
		// Accepting only the first would make a node answer on its own call and
		// silently drop every application.
		if len(args) == 0 {
			s.reply("WRONG")
			return
		}
		if err := s.sess.SetCallsigns(args[0], args[1:]...); err != nil {
			s.log.Warn("refused MYCALL", "err", err)
			s.reply("WRONG")
			return
		}
		s.mu.Lock()
		s.mycall = args[0]
		s.mu.Unlock()
		s.log.Info("station callsigns set", "mycall", args[0], "aliases", args[1:])
		s.reply("OK")

	case "LISTEN":
		if len(args) == 0 {
			s.reply("WRONG")
			return
		}
		if s.cfg.Monitor && !strings.EqualFold(args[0], "OFF") {
			// Answering a call means transmitting an acknowledgement.
			s.log.Warn("refused LISTEN ON: this station is monitor-only")
			s.reply("WRONG")
			return
		}
		on := !strings.EqualFold(args[0], "OFF")
		s.mu.Lock()
		s.listen = on
		s.mu.Unlock()
		s.sess.SetListen(on)
		s.reply("OK")

	case "CONNECT":
		// "CONNECT <mycall> <target>" is the form the clients send.
		if len(args) < 2 {
			s.reply("WRONG")
			return
		}
		if s.cfg.Monitor {
			s.log.Warn("refused CONNECT: this station is monitor-only")
			s.reply("WRONG")
			return
		}
		// VARA FM digipeating is a real two-hop addressed relay, answered as
		// CONNECTED src dst VIA d1 d2 BW. Silently dropping the VIA clause and
		// calling direct is worse than refusing: the operator asked to reach a
		// station through a path, and a direct call either fails or — if the
		// station happens to be audible — succeeds while quietly not being the
		// contact that was requested.
		for _, a := range args[2:] {
			if strings.EqualFold(a, "VIA") {
				s.log.Warn("refused CONNECT VIA: digipeated paths are not implemented",
					"target", args[1], "path", args[3:])
				s.reply("WRONG")
				return
			}
		}
		target := strings.ToUpper(args[1])
		s.reply("OK")
		go func() {
			if err := s.sess.Connect(target); err != nil {
				s.log.Info("connect failed", "target", target, "err", err)
				s.reply("DISCONNECTED")
			}
		}()

	case "DISCONNECT":
		s.reply("OK")
		go func() { _ = s.sess.Disconnect() }()

	case "ABORT":
		// A dirty disconnect: drop the queue, transmit nothing, let the far end
		// time out. That is the documented difference from DISCONNECT.
		s.reply("OK")
		go func() { _ = s.sess.Abort() }()

	case "VERSION":
		// The reply must begin with the word VERSION, because clients strip
		// that prefix to read the rest. Everything after it names this software
		// honestly: an operator reading the string, or a directory listing a
		// node, must be able to tell what is really on the air.
		s.reply("VERSION " + s.cfg.Version)

	case "CLEANTXBUFFER":
		// Sent by BPQ32 immediately before DISCONNECT to drop queued traffic.
		s.reply("OK")

	case "CHAT":
		// CHAT ON implies LISTEN ON. This is a hard dependency, not a
		// convenience: chat clients issue no separate LISTEN, so treating CHAT
		// as a no-op leaves them permanently unable to receive a call, which
		// looks to the operator like the modem is deaf.
		if len(args) == 0 {
			s.reply("WRONG")
			return
		}
		on := !strings.EqualFold(args[0], "OFF")
		if on && s.cfg.Monitor {
			s.log.Warn("refused CHAT ON: this station is monitor-only")
			s.reply("WRONG")
			return
		}
		s.mu.Lock()
		s.listen = on
		s.mu.Unlock()
		s.sess.SetListen(on)
		s.reply("OK")

	case "PUBLIC", "CWID", "CQFRAME", "COMPRESSION", "P2P", "WINLINK", "RETRIES", "CALLINT", "IGNOREKISSDCD":
		// Accepted for client compatibility. Compression and bandwidth are
		// properties of a waveform this modem does not have yet; accepting the
		// command without acting on it keeps clients happy and is recorded
		// honestly in docs/TNC.md rather than pretended otherwise.
		s.reply("OK")

	case "BUFFER":
		s.reply(fmt.Sprintf("BUFFER %d", s.sess.Outbound()))

	default:
		// Bandwidth commands are spelled BW2300, BW500 and so on, with no
		// space. They are HF vocabulary and an HF client may still send them,
		// so they are still accepted — but they no longer change what this
		// station advertises. The profile is chosen when the modem is built,
		// from the operator's knowledge of which socket on the radio the audio
		// goes through, and a client cannot widen a radio by asking for more
		// hertz. A request that agrees with the configured profile is accepted;
		// one that does not is refused, because answering OK and then
		// transmitting something else is the dishonest option.
		if strings.HasPrefix(verb, "BW") {
			if n, err := strconv.Atoi(strings.TrimPrefix(verb, "BW")); err == nil {
				s.mu.Lock()
				have := s.bandwidth
				s.mu.Unlock()
				if fmBandwidth(n) == have {
					s.reply("OK")
					return
				}
				s.log.Debug("bandwidth request refused: the profile is set on this station",
					"asked", n, "profile", have)
				s.reply("WRONG")
				return
			}
		}
		s.log.Debug("unsupported command", "verb", verb)
		s.reply("WRONG")
	}
}

// hostGone releases everything the departed client was holding.
//
// The bug this fixes: a client that crashes mid-session leaves the radio link
// established, so the far end waits on a station that is no longer listening to
// anyone and the channel stays occupied. Tearing the link down is the honest
// response — the conversation genuinely has no other end any more.
func (s *Server) hostGone() {
	s.log.Info("command client disconnected; releasing what it held")

	// Stop answering calls: the client that asked us to is gone.
	s.mu.Lock()
	s.listen = false
	dataConn := s.dataConn
	s.dataConn = nil
	s.mu.Unlock()
	s.sess.SetListen(false)

	if dataConn != nil {
		dataConn.Close()
	}

	if s.sess.State() == arq.StateConnected {
		s.log.Warn("host disconnected mid-session; tearing down the radio link")
		go func() {
			if err := s.sess.Disconnect(); err != nil {
				s.log.Info("teardown after host loss failed", "err", err)
			}
		}()
	}
}

// serveData carries session payload in both directions as a raw byte stream.
func (s *Server) serveData(_ context.Context, conn net.Conn) {
	tuneKeepAlive(conn, s.log)
	s.mu.Lock()
	prev := s.dataConn
	s.dataConn = conn
	cmdConn := s.cmdConn
	s.mu.Unlock()
	if prev != nil {
		prev.Close()
	}
	// The data stream carries a session's traffic, so it ought to come from
	// whichever host is issuing the commands. A mismatch is not refused —
	// clients open the two sockets in their own order and some sit behind
	// address translation — but it is worth saying out loud, because on a
	// station bound to anything other than loopback it means someone else is
	// feeding traffic into this session.
	if cmdConn != nil {
		cmdHost, _, _ := net.SplitHostPort(cmdConn.RemoteAddr().String())
		dataHost, _, _ := net.SplitHostPort(conn.RemoteAddr().String())
		if cmdHost != dataHost {
			s.log.Warn("data and command connections come from different hosts",
				"command", cmdHost, "data", dataHost)
		}
	}

	defer func() {
		s.mu.Lock()
		if s.dataConn == conn {
			s.dataConn = nil
		}
		s.mu.Unlock()
		conn.Close()
	}()

	buf := make([]byte, 4096)
	for {
		n, err := conn.Read(buf)
		if n > 0 {
			chunk := make([]byte, n)
			copy(chunk, buf[:n])
			if err := s.sess.Send(chunk); err != nil {
				s.log.Info("send failed", "err", err)
			}
		}
		if err != nil {
			if err != io.EOF {
				s.log.Debug("data connection closed", "err", err)
			}
			return
		}
	}
}

// pumpEvents turns link events into the dialect's asynchronous notifications.
func (s *Server) pumpEvents(ctx context.Context) {
	bufTicker := time.NewTicker(500 * time.Millisecond)
	defer bufTicker.Stop()
	// Clients expect a periodic sign of life on an otherwise idle socket.
	aliveTicker := time.NewTicker(60 * time.Second)
	defer aliveTicker.Stop()
	for {
		select {
		case <-ctx.Done():
			return

		case <-aliveTicker.C:
			s.reply("IAMALIVE")

		case <-bufTicker.C:
			// Clients poll progress through BUFFER; report it when it changes.
			n := s.sess.Outbound()
			s.mu.Lock()
			changed := n != s.lastBuf
			s.lastBuf = n
			s.mu.Unlock()
			if changed {
				s.reply(fmt.Sprintf("BUFFER %d", n))
			}

		case ev, ok := <-s.sess.Events():
			if !ok {
				return
			}
			switch ev.Kind {
			case arq.EventConnected:
				s.mu.Lock()
				me, bw := s.mycall, s.bandwidth
				s.mu.Unlock()
				// Callsigns are reported in call order: the calling station
				// first, the called station second. Clients decide whether a
				// session is theirs by matching their own callsign against a
				// specific position, so this order is load-bearing.
				if ev.Inbound {
					called := ev.CalledAs
					if called == "" {
						called = me
					}
					s.reply(fmt.Sprintf("CONNECTED %s %s %s", ev.Peer, called, bw))
				} else {
					s.reply(fmt.Sprintf("CONNECTED %s %s %s", me, ev.Peer, bw))
				}
			case arq.EventDisconnected:
				s.reply("DISCONNECTED")
			case arq.EventData:
				s.writeData(ev.Data)
			case arq.EventPending:
				// Tells the host to pause scanning while a call is answered.
				s.reply("PENDING")
			case arq.EventCancelPending:
				// The release half of that lock: without it a scanning node
				// stays parked for several intervals after every failed call.
				s.reply(fmt.Sprintf("CANCELPENDING %s", ev.Peer))
			case arq.EventBusy:
				if ev.Busy {
					s.reply("BUSY ON")
				} else {
					s.reply("BUSY OFF")
				}
			case arq.EventStatus:
				s.reply(ev.Text)
			}
		}
	}
}

// SetBusy reports a channel-occupancy transition to the host. Clients block
// before transmitting while the channel is busy and resume on the clear edge,
// so both edges must be reported.
func (s *Server) SetBusy(busy bool) {
	if busy {
		s.reply("BUSY ON")
	} else {
		s.reply("BUSY OFF")
	}
}

// SetPTT reports transmitter state to the host, which some clients forward to
// their own rig control.
func (s *Server) SetPTT(on bool) {
	if on {
		s.reply("PTT ON")
	} else {
		s.reply("PTT OFF")
	}
}

func (s *Server) reply(msg string) {
	s.mu.Lock()
	conn := s.cmdConn
	s.mu.Unlock()
	if conn == nil {
		return
	}
	_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.WriteString(conn, msg+"\r"); err != nil {
		s.log.Debug("command write failed", "err", err)
	}
}

func (s *Server) writeData(b []byte) {
	s.mu.Lock()
	conn := s.dataConn
	s.mu.Unlock()
	if conn == nil {
		s.log.Warn("received data but no client is attached to the data port", "bytes", len(b))
		return
	}
	_ = conn.SetWriteDeadline(time.Now().Add(30 * time.Second))
	if _, err := conn.Write(b); err != nil {
		s.log.Info("data write failed", "err", err)
	}
}
