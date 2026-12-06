package deadmesh

import (
	"context"
	"io"
	"net"
	"testing"
	"time"
)

// echoListener is a plain TCP echo server the bridge dials to.
func echoListener(t *testing.T) (addr string, closeFn func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_, _ = io.Copy(c, c)
			}(c)
		}
	}()
	return ln.Addr().String(), func() { _ = ln.Close() }
}

// socksConnect performs a greeting + CONNECT to addr via the bridge and
// returns the established client connection.
func socksConnect(t *testing.T, bridgeAddr, addr string) net.Conn {
	t.Helper()
	c, err := net.DialTimeout("tcp", bridgeAddr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	// Greeting: VER=5, 1 method, no-auth.
	if _, err := c.Write([]byte{0x05, 0x01, 0x00}); err != nil {
		t.Fatal(err)
	}
	resp := make([]byte, 2)
	if _, err := io.ReadFull(c, resp); err != nil {
		t.Fatal(err)
	}
	if resp[0] != 0x05 || resp[1] != 0x00 {
		t.Fatalf("greeting reply = %v, want [5 0]", resp)
	}
	// CONNECT to an IPv4 target.
	host, port, _ := net.SplitHostPort(addr)
	ip := net.ParseIP(host).To4()
	req := []byte{0x05, 0x01, 0x00, 0x01, ip[0], ip[1], ip[2], ip[3]}
	p, _ := net.LookupPort("tcp", port)
	req = append(req, byte(p>>8), byte(p))
	if _, err := c.Write(req); err != nil {
		t.Fatal(err)
	}
	rep := make([]byte, 10)
	if _, err := io.ReadFull(c, rep); err != nil {
		t.Fatal(err)
	}
	if rep[1] != 0x00 {
		t.Fatalf("CONNECT reply = %v, want REP 0x00", rep)
	}
	return c
}

func TestStartRefusesNonP4(t *testing.T) {
	for _, tier := range []string{"P1", "P2", "P3", ""} {
		if _, err := Start(Config{Listen: "127.0.0.1:0", StateDir: t.TempDir()}, tier); err == nil {
			t.Errorf("Start on %q must return ErrNotP4", tier)
		} else if err != ErrNotP4 {
			t.Errorf("Start on %q: err = %v, want ErrNotP4", tier, err)
		}
	}
}

func TestConnectRelays(t *testing.T) {
	echoAddr, stop := echoListener(t)
	defer stop()
	srv, err := Start(Config{Listen: "127.0.0.1:0", StateDir: t.TempDir()}, "P4")
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Stop()
	c := socksConnect(t, srv.Addr(), echoAddr)
	defer c.Close()
	if _, err := c.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 4)
	if _, err := io.ReadFull(c, buf); err != nil || string(buf) != "ping" {
		t.Fatalf("echo through bridge = %q, err %v", buf, err)
	}
}

func TestConnectDomainATYP(t *testing.T) {
	echoAddr, stop := echoListener(t)
	defer stop()
	srv, err := Start(Config{Listen: "127.0.0.1:0", StateDir: t.TempDir()}, "P4")
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Stop()
	c, err := net.DialTimeout("tcp", srv.Addr(), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.Write([]byte{0x05, 0x01, 0x00}); err != nil {
		t.Fatal(err)
	}
	resp := make([]byte, 2)
	if _, err := io.ReadFull(c, resp); err != nil {
		t.Fatal(err)
	}
	// CONNECT to "localhost:<port>" (ATYP 0x03).
	_, port, _ := net.SplitHostPort(echoAddr)
	host := "localhost"
	req := []byte{0x05, 0x01, 0x00, 0x03, byte(len(host))}
	req = append(req, host...)
	p, _ := net.LookupPort("tcp", port)
	req = append(req, byte(p>>8), byte(p))
	if _, err := c.Write(req); err != nil {
		t.Fatal(err)
	}
	rep := make([]byte, 10)
	if _, err := io.ReadFull(c, rep); err != nil {
		t.Fatal(err)
	}
	if rep[1] != 0x00 {
		t.Fatalf("domain CONNECT reply = %v, want REP 0x00", rep)
	}
	if _, err := c.Write([]byte("hi")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 2)
	if _, err := io.ReadFull(c, buf); err != nil || string(buf) != "hi" {
		t.Fatalf("domain echo = %q, err %v", buf, err)
	}
}

func TestBindRejected(t *testing.T) {
	srv, err := Start(Config{Listen: "127.0.0.1:0", StateDir: t.TempDir()}, "P4")
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Stop()
	c, err := net.DialTimeout("tcp", srv.Addr(), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.Write([]byte{0x05, 0x01, 0x00}); err != nil {
		t.Fatal(err)
	}
	resp := make([]byte, 2)
	if _, err := io.ReadFull(c, resp); err != nil {
		t.Fatal(err)
	}
	// BIND (0x02) to 127.0.0.1:9.
	if _, err := c.Write([]byte{0x05, 0x02, 0x00, 0x01, 127, 0, 0, 1, 0, 9}); err != nil {
		t.Fatal(err)
	}
	rep := make([]byte, 10)
	if _, err := io.ReadFull(c, rep); err != nil {
		t.Fatal(err)
	}
	if rep[1] != 0x07 {
		t.Fatalf("BIND reply = %v, want REP 0x07 (command not supported)", rep)
	}
}

func TestUDPAssociateRejected(t *testing.T) {
	srv, err := Start(Config{Listen: "127.0.0.1:0", StateDir: t.TempDir()}, "P4")
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Stop()
	c, err := net.DialTimeout("tcp", srv.Addr(), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.Write([]byte{0x05, 0x01, 0x00}); err != nil {
		t.Fatal(err)
	}
	resp := make([]byte, 2)
	if _, err := io.ReadFull(c, resp); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Write([]byte{0x05, 0x03, 0x00, 0x01, 127, 0, 0, 1, 0, 9}); err != nil {
		t.Fatal(err)
	}
	rep := make([]byte, 10)
	if _, err := io.ReadFull(c, rep); err != nil {
		t.Fatal(err)
	}
	if rep[1] != 0x07 {
		t.Fatalf("UDP ASSOCIATE reply = %v, want REP 0x07", rep)
	}
}

func TestAuthRequiredRejected(t *testing.T) {
	srv, err := Start(Config{Listen: "127.0.0.1:0", StateDir: t.TempDir()}, "P4")
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Stop()
	c, err := net.DialTimeout("tcp", srv.Addr(), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	// Greeting offering only username/password (0x02).
	if _, err := c.Write([]byte{0x05, 0x01, 0x02}); err != nil {
		t.Fatal(err)
	}
	resp := make([]byte, 2)
	if _, err := io.ReadFull(c, resp); err != nil {
		t.Fatal(err)
	}
	if resp[0] != 0x05 || resp[1] != 0xFF {
		t.Fatalf("auth-only greeting reply = %v, want [5 0xFF]", resp)
	}
}

func TestStateFile(t *testing.T) {
	dir := t.TempDir()
	srv, err := Start(Config{Listen: "127.0.0.1:0", StateDir: dir}, "P4")
	if err != nil {
		t.Fatal(err)
	}
	st, err := ReadState(dir)
	if err != nil || !st.Active || st.ActiveTier != "P4" {
		t.Fatalf("state while running = %+v, err %v", st, err)
	}
	srv.Stop()
	st, err = ReadState(dir)
	if err != nil || st.Active {
		t.Fatalf("state after stop = %+v, err %v (want inactive)", st, err)
	}
}

func TestStopDrains(t *testing.T) {
	echoAddr, stop := echoListener(t)
	defer stop()
	srv, err := Start(Config{Listen: "127.0.0.1:0", StateDir: t.TempDir()}, "P4")
	if err != nil {
		t.Fatal(err)
	}
	c := socksConnect(t, srv.Addr(), echoAddr)
	// The session is in flight; Stop must drain it (client closes when
	// the server half closes) and return within the grace period.
	done := make(chan struct{})
	go func() {
		_ = c.Close()
		srv.Stop()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(DrainGrace + 5*time.Second):
		t.Fatal("Stop did not return within the drain grace")
	}
	_ = context.Background
}
