// Package deadmesh is the Phase 4 deadmesh SOCKS5 bridge (ADR-021):
// a minimal RFC 1928 SOCKS5 proxy, no-auth, CONNECT-only, that runs
// ONLY while the active uplink tier is P4 (R5). The failover daemon
// starts it on dtn-enabled and stops it (with a 5 s drain) on
// dtn-disabled. The bridge never becomes the default path while P1–P3
// are healthy: Start returns ErrNotP4 unless the caller says the
// active tier is P4, and `ngpfi deadmesh serve` refuses (exit 3)
// unless the failover state file says P4.
//
// Wire protocol: greeting (no-auth only — a client asking for auth
// gets 0xFF), CONNECT only (other commands → 0x07 command-not-
// supported; UDP ASSOCIATE → 0x07), ATYP 0x01 (IPv4) / 0x03 (domain)
// / 0x04 (IPv6). Dial timeout is 10 s. The dialer is pluggable: the
// default dials directly; a mesh transport binding (Phase 5 seam)
// plugs in without changing the protocol handling.
//
// State: deadmesh-state.json (listening address, active flag, started
// time) + deadmesh.lock flock, both under the state dir.
package deadmesh

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

// ErrNotP4 is returned by Start (and by the CLI) when the active tier
// is not P4: the bridge must never run while an IP uplink is healthy.
var ErrNotP4 = errors.New("deadmesh: active tier is not P4 — bridge stays inactive")

// DialTimeout bounds the outbound connect (10 s, ADR-021).
const DialTimeout = 10 * time.Second

// DrainGrace is the window Stop waits for in-flight sessions to
// finish before force-closing them (5 s, ADR-021).
const DrainGrace = 5 * time.Second

// State is deadmesh-state.json.
type State struct {
	Listening  string    `json:"listening"`
	Active     bool      `json:"active"`
	ActiveTier string    `json:"active_tier"`
	StartedAt  time.Time `json:"started_at"`
	Sessions   int       `json:"sessions"`
}

// Dialer dials the outbound leg for a CONNECT. The default dials
// directly (net.Dialer); a mesh transport binding plugs in here.
type Dialer interface {
	DialContext(ctx context.Context, network, address string) (net.Conn, error)
}

// directDialer is the default: plain TCP dial.
type directDialer struct{}

func (directDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, network, address)
}

// Server is a running deadmesh bridge.
type Server struct {
	listen   string
	stateDir string
	dialer   Dialer
	ln       net.Listener
	mu       sync.Mutex
	sessions map[net.Conn]struct{}
	wg       sync.WaitGroup
	done     chan struct{}
	once     sync.Once
}

// Config is the bridge configuration.
type Config struct {
	Listen   string // default 127.0.0.1:1080
	StateDir string
	Dialer   Dialer // nil → direct dial
}

// Start launches the bridge for the given active tier; it returns
// ErrNotP4 unless tier == "P4".
func Start(cfg Config, activeTier string) (*Server, error) {
	if activeTier != "P4" {
		return nil, ErrNotP4
	}
	if cfg.Listen == "" {
		cfg.Listen = "127.0.0.1:1080"
	}
	if cfg.Dialer == nil {
		cfg.Dialer = directDialer{}
	}
	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return nil, fmt.Errorf("deadmesh: listen %s: %w", cfg.Listen, err)
	}
	s := &Server{
		listen:   ln.Addr().String(),
		stateDir: cfg.StateDir,
		dialer:   cfg.Dialer,
		ln:       ln,
		sessions: map[net.Conn]struct{}{},
		done:     make(chan struct{}),
	}
	if cfg.StateDir != "" {
		_ = s.writeStateLocked(true, activeTier)
	}
	s.wg.Add(1)
	go s.acceptLoop()
	return s, nil
}

// Addr returns the address the bridge is listening on.
func (s *Server) Addr() string { return s.listen }

// Listening returns the listening address and whether the bridge is up.
func (s *Server) Listening() (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.listen, s.ln != nil
}

// acceptLoop accepts client connections until Stop.
func (s *Server) acceptLoop() {
	defer s.wg.Done()
	for {
		c, err := s.ln.Accept()
		if err != nil {
			select {
			case <-s.done:
				return
			default:
				return
			}
		}
		s.mu.Lock()
		s.sessions[c] = struct{}{}
		s.mu.Unlock()
		s.wg.Add(1)
		go s.handle(c)
	}
}

// Stop closes the listener, drains in-flight sessions for up to
// DrainGrace, then force-closes anything left, and marks the state
// file inactive.
func (s *Server) Stop() {
	s.once.Do(func() { close(s.done) })
	_ = s.ln.Close()
	// Drain: wait for sessions, up to the grace period.
	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(DrainGrace):
		s.mu.Lock()
		for c := range s.sessions {
			_ = c.Close()
		}
		s.mu.Unlock()
		<-done
	}
	if s.stateDir != "" {
		_ = s.writeStateLocked(false, "")
	}
}

// writeStateLocked writes deadmesh-state.json under the flock.
func (s *Server) writeStateLocked(active bool, tier string) error {
	if s.stateDir == "" {
		return nil
	}
	lockPath := filepath.Join(s.stateDir, "deadmesh.lock")
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	s.mu.Lock()
	n := len(s.sessions)
	s.mu.Unlock()
	st := State{
		Listening:  s.listen,
		Active:     active,
		ActiveTier: tier,
		StartedAt:  time.Now().UTC(),
		Sessions:   n,
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(s.stateDir, "deadmesh-state.json.tmp")
	if err := os.WriteFile(tmp, append(data, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(s.stateDir, "deadmesh-state.json"))
}

// ReadState reads deadmesh-state.json; a missing file is inactive.
func ReadState(stateDir string) (State, error) {
	var st State
	data, err := os.ReadFile(filepath.Join(stateDir, "deadmesh-state.json"))
	if err != nil {
		if os.IsNotExist(err) {
			return st, nil
		}
		return st, err
	}
	if err := json.Unmarshal(data, &st); err != nil {
		return st, fmt.Errorf("deadmesh-state.json: invalid JSON: %w", err)
	}
	return st, nil
}

// handle runs one SOCKS5 session: greeting → CONNECT → relay.
func (s *Server) handle(client net.Conn) {
	defer s.wg.Done()
	defer func() {
		s.mu.Lock()
		delete(s.sessions, client)
		s.mu.Unlock()
		_ = client.Close()
	}()
	if err := s.handshake(client); err != nil {
		return
	}
}

// handshake performs the greeting and CONNECT. Errors just close the
// connection (a SOCKS5 client reads the error reply first).
func (s *Server) handshake(client net.Conn) error {
	// Greeting: VER, NMETHODS, METHODS.
	hdr := make([]byte, 2)
	if _, err := io.ReadFull(client, hdr); err != nil {
		return err
	}
	if hdr[0] != 0x05 {
		return errors.New("deadmesh: not SOCKS5")
	}
	methods := make([]byte, int(hdr[1]))
	if _, err := io.ReadFull(client, methods); err != nil {
		return err
	}
	noAuth := false
	for _, m := range methods {
		if m == 0x00 {
			noAuth = true
		}
	}
	if !noAuth {
		_, _ = client.Write([]byte{0x05, 0xFF}) // no acceptable methods
		return errors.New("deadmesh: client requires auth")
	}
	if _, err := client.Write([]byte{0x05, 0x00}); err != nil {
		return err
	}
	// Request: VER, CMD, RSV, ATYP, DST.ADDR, DST.PORT.
	req := make([]byte, 4)
	if _, err := io.ReadFull(client, req); err != nil {
		return err
	}
	if req[0] != 0x05 {
		return errors.New("deadmesh: bad request version")
	}
	if req[1] != 0x01 { // CONNECT only; 0x07 = command not supported
		_ = writeReply(client, 0x07, nil)
		return fmt.Errorf("deadmesh: unsupported command 0x%02x", req[1])
	}
	addr, err := readAddress(client, req[3])
	if err != nil {
		_ = writeReply(client, 0x08, nil)
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), DialTimeout)
	defer cancel()
	remote, err := s.dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		_ = writeReply(client, 0x05, nil) // connection refused
		return err
	}
	defer remote.Close()
	if err := writeReply(client, 0x00, remote.LocalAddr()); err != nil {
		return err
	}
	// Relay both directions until either side closes.
	relay(client, remote)
	return nil
}

// readAddress reads DST.ADDR + DST.PORT for ATYP 0x01/0x03/0x04.
func readAddress(r io.Reader, atyp byte) (string, error) {
	switch atyp {
	case 0x01: // IPv4
		b := make([]byte, 6)
		if _, err := io.ReadFull(r, b); err != nil {
			return "", err
		}
		return fmt.Sprintf("%d.%d.%d.%d:%d", b[0], b[1], b[2], b[3], binary.BigEndian.Uint16(b[4:6])), nil
	case 0x03: // domain
		lb := make([]byte, 1)
		if _, err := io.ReadFull(r, lb); err != nil {
			return "", err
		}
		n := int(lb[0])
		b := make([]byte, n+2)
		if _, err := io.ReadFull(r, b); err != nil {
			return "", err
		}
		return fmt.Sprintf("%s:%d", string(b[:n]), binary.BigEndian.Uint16(b[n:])), nil
	case 0x04: // IPv6
		b := make([]byte, 18)
		if _, err := io.ReadFull(r, b); err != nil {
			return "", err
		}
		ip := net.IP(b[:16])
		return fmt.Sprintf("[%s]:%d", ip.String(), binary.BigEndian.Uint16(b[16:18])), nil
	default:
		return "", fmt.Errorf("deadmesh: unsupported ATYP 0x%02x", atyp)
	}
}

// writeReply writes the SOCKS5 reply: VER, REP, RSV, ATYP, BND.ADDR,
// BND.PORT. On success the bound address is the local side of the
// outbound connection; on failure it is 0.0.0.0:0.
func writeReply(w io.Writer, rep byte, bound net.Addr) error {
	var b []byte
	if bound != nil {
		if ta, ok := bound.(*net.TCPAddr); ok {
			if ip4 := ta.IP.To4(); ip4 != nil {
				b = []byte{0x05, rep, 0x00, 0x01, ip4[0], ip4[1], ip4[2], ip4[3],
					byte(ta.Port >> 8), byte(ta.Port)}
			} else {
				b = []byte{0x05, rep, 0x00, 0x04}
				b = append(b, ta.IP.To16()...)
				b = append(b, byte(ta.Port>>8), byte(ta.Port))
			}
		}
	}
	if b == nil {
		b = []byte{0x05, rep, 0x00, 0x01, 0, 0, 0, 0, 0, 0}
	}
	_, err := w.Write(b)
	return err
}

// relay copies bytes in both directions until one side closes.
func relay(a, b net.Conn) {
	done := make(chan struct{}, 2)
	go func() {
		_, _ = io.Copy(a, b)
		done <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(b, a)
		done <- struct{}{}
	}()
	<-done
}
