#!/usr/bin/env python3
"""NGP-FI LoRa bridge (Phase 3, Gate G3 b).

Connects two Reticulum PipeInterface endpoints through the modelled
LoRa link, so a REAL Reticulum handshake (real identities, real config,
real Link establishment) runs across the §9 LoRa model.

Two modes, one script (stdlib only — it runs under any python3):
  --hub       central hub: listens on a Unix socket, accepts exactly two
              endpoint connections (A and B), and forwards HDLC frames
              between them with the LoRa link model applied per frame
              (delay + loss from sim/radio-emulator, seeded).
  --endpoint  spawned by Reticulum's PipeInterface (its stdin/stdout IS
              the pipe): shuttles bytes between RNS and the hub.

Framing: RNS PipeInterface packetizes with simplified HDLC (FLAG 0x7E,
ESC 0x7D). Consecutive frames in the RNS byte stream SHARE one FLAG
byte (the closing FLAG of frame N is the opening FLAG of frame N+1),
and the PipeInterface decoder only buffers bytes while it is inside a
frame — it enters a frame on a FLAG and delivers on the next FLAG, so
a frame that arrives without its own opening FLAG is silently
dropped. The hub splits the byte stream on FLAG bytes and therefore
receives each frame as data + closing FLAG only; it MUST re-add the
opening FLAG when forwarding (FLAG + data + FLAG) or the receiving
RNS drops every other frame — in practice the LRRTT packet that
activates the responder's link, which is exactly how the handshake
used to fail (link request and data packet arrived, LRRTT did not).
The transit delay is modelled on the original frame length; the one
re-added FLAG byte is framing overhead, not modelled traffic.

Link model (documented, in-range): the LoRa profile FLOOR — 1 s
latency, 5% loss, 1 kbps (all inside the documented LoRa ranges
1–30 s, 5–20%, ~1 kbps). The ceiling would make a 3-packet handshake
take up to 3 minutes; the floor is the honest, disclosed stand-in
(ADR-014). The hub logs forwarded/dropped counts + measured delays,
and writes a stats JSON on exit.

Usage (driven by tests/e2e/mesh-reticulum-handshake.py):
  python3 lora_bridge.py --hub --uds /tmp/lora-hub.sock --seed 42
  python3 lora_bridge.py --endpoint --hub /tmp/lora-hub.sock
"""
import argparse
import importlib.util
import os
import random
import select
import socket
import sys
import threading
import time

ROOT = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", ".."))
sys.path.insert(0, os.path.join(ROOT, "sim", "radio-emulator"))
import emulator  # noqa: E402

FLAG = 0x7E

# LoRa profile FLOOR (in-range; see module docstring).
LORA_FLOOR = {"bandwidth_kbps": (1, 1), "latency_ms": (1000, 1000), "loss_pct": (5, 5)}


def split_frames(buf):
    """Split a byte buffer on HDLC FLAG bytes. Returns (frames, rest):
    each frame is the raw bytes up to and including its closing FLAG.
    A leading FLAG with no preceding data yields an empty frame, which
    is dropped (it is the shared delimiter between two frames)."""
    frames = []
    while True:
        idx = buf.find(bytes([FLAG]))
        if idx < 0:
            return frames, buf
        frame = bytes(buf[:idx + 1])
        buf = buf[idx + 1:]
        if len(frame) > 1:  # skip bare shared delimiters
            frames.append(frame)


class Hub:
    """Two endpoints, one modelled LoRa link between them."""

    def __init__(self, uds_path, seed=42, stats_path=None):
        self.uds_path = uds_path
        self.rng = random.Random(seed)
        self.stats_path = stats_path
        self.stats = {"forwarded": 0, "dropped_loss": 0, "frames": 0,
                      "delays_ms": [], "started_at": time.time()}
        self.lock = threading.Lock()
        self.stop = threading.Event()
        if os.path.exists(uds_path):
            os.unlink(uds_path)
        self.server = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self.server.bind(uds_path)
        self.server.listen(2)
        self.peers = []  # [conn_a, conn_b]

    def _record(self, **kw):
        with self.lock:
            for k, v in kw.items():
                if k == "delay_ms":
                    self.stats["delays_ms"].append(v)
                else:
                    self.stats[k] += v
        self._write_stats()

    def _write_stats(self):
        if not self.stats_path:
            return
        # Unique tmp per call: the two pump threads both record stats,
        # and a shared tmp name races (one thread's os.replace removes
        # the file the other thread is about to replace, killing that
        # pump with FileNotFoundError and silently stopping traffic in
        # one direction). Same-directory tmp keeps the replace atomic.
        tmp = f"{self.stats_path}.{threading.get_ident()}.tmp"
        with open(tmp, "w") as f:
            import json
            json.dump(self.stats, f, indent=2, sort_keys=True)
        os.replace(tmp, self.stats_path)

    def _pump(self, src, dst):
        """Read frames from src, model them, deliver to dst."""
        buf = b""
        src.settimeout(0.5)
        while not self.stop.is_set():
            try:
                chunk = src.recv(65535)
            except socket.timeout:
                continue
            except OSError:
                return
            if not chunk:
                return
            buf += chunk
            frames, buf = split_frames(buf)
            for frame in frames:
                self._record(frames=1)
                loss = self.rng.uniform(*LORA_FLOOR["loss_pct"])
                if emulator.should_drop(loss, self.rng):
                    self._record(dropped_loss=1)
                    continue
                delay_ms = emulator.transit_time_ms(LORA_FLOOR, len(frame), self.rng)
                self._record(delay_ms=round(delay_ms, 1))
                time.sleep(delay_ms / 1000.0)
                try:
                    # Re-add the opening FLAG (see module docstring):
                    # RNS shares one FLAG between consecutive frames and
                    # its decoder drops a frame that arrives without one.
                    dst.sendall(bytes([FLAG]) + frame)
                    self._record(forwarded=1)
                except OSError:
                    return

    def run(self):
        print(f"lora-hub: listening on {self.uds_path}", flush=True)
        try:
            # Accept pairs in a loop, not once: an endpoint exits
            # whenever RNS restarts its pipe subprocess (or the
            # endpoint itself dies on backpressure), and RNS
            # respawns it. The old design accepted exactly two
            # connections and then never accepted again, so a
            # respawned endpoint sat in the listen backlog until
            # connects were refused ("hub not reachable") and the
            # link died permanently after a single transient exit
            # (observed 2026-12-06: one exit at 02:22:14 killed a
            # handshake that had already established its link).
            # Now a dead side tears the pair down: both sockets are
            # closed so the surviving endpoint exits promptly and
            # RNS respawns it, and a fresh pair is accepted. RNS
            # links retry on timeout, so the handshake recovers.
            while not self.stop.is_set():
                self.peers = []
                while len(self.peers) < 2 and not self.stop.is_set():
                    self.server.settimeout(0.5)
                    try:
                        conn, _ = self.server.accept()
                    except socket.timeout:
                        continue
                    self.peers.append(conn)
                    print(f"lora-hub: endpoint {len(self.peers)}/2 connected", flush=True)
                if len(self.peers) < 2:
                    return
                a, b = self.peers
                ta = threading.Thread(target=self._pump, args=(a, b), daemon=True)
                tb = threading.Thread(target=self._pump, args=(b, a), daemon=True)
                ta.start()
                tb.start()
                while not self.stop.is_set():
                    if not ta.is_alive() or not tb.is_alive():
                        break
                    time.sleep(0.2)
                for c in self.peers:
                    try:
                        c.close()
                    except OSError:
                        pass
                # The old pump threads are daemons bound to the
                # closed sockets; their next recv/send raises and
                # they return without touching the fresh pair.
        finally:
            self.stop.set()
            for c in self.peers:
                try:
                    c.close()
                except OSError:
                    pass
            try:
                self.server.close()
            except OSError:
                pass
            if os.path.exists(self.uds_path):
                os.unlink(self.uds_path)
            self._write_stats()
            print(f"lora-hub: stopped {self.stats}", flush=True)


def _send_all(sock, data):
    """Send all bytes on a non-blocking socket, waiting for
    writability instead of dying on backpressure. `sock.sendall`
    on a non-blocking socket raises BlockingIOError when the
    kernel buffer is full — the old code caught that as a fatal
    OSError and exited, which is what killed the endpoint (and,
    with the old accept-once hub, the link) whenever the hub was
    slow to drain (it sleeps ~2.5 s per frame modelling LoRa
    delay). Returns False if the socket closes or stays
    unwritable for 30 s (the hub is gone; exit and let RNS
    respawn)."""
    view = memoryview(data)
    deadline = time.time() + 30
    while view:
        try:
            n = sock.send(view)
        except BlockingIOError:
            if time.time() > deadline:
                return False
            _, w, _ = select.select([], [sock], [], 5)
            if sock not in w:
                continue
            continue
        except (OSError, BrokenPipeError):
            return False
        if n == 0:
            return False
        view = view[n:]
    return True


def run_endpoint(hub_path):
    """Shuttle stdin/stdout (the RNS pipe) <-> the hub socket."""
    sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
    deadline = time.time() + 30
    while True:
        try:
            sock.connect(hub_path)
            break
        except (FileNotFoundError, ConnectionRefusedError):
            if time.time() > deadline:
                print("lora-bridge: hub not reachable", file=sys.stderr)
                return 1
            time.sleep(0.2)
    sock.setblocking(False)
    stdin_fd = sys.stdin.buffer.fileno()
    stdout = sys.stdout.buffer
    # Exit reasons are logged with a timestamp: the endpoint used to
    # die silently mid-handshake (observed 2026-12-06, three runs),
    # and RNS only reports that it died, never why. Every exit path
    # below says which one it took.
    def _exit_why(why):
        print(f"lora-bridge: endpoint exiting: {why} "
              f"({time.strftime('%H:%M:%S')})", file=sys.stderr, flush=True)
    try:
        while True:
            readable, _, _ = select.select([stdin_fd, sock], [], [], 0.5)
            if stdin_fd in readable:
                chunk = os.read(stdin_fd, 65535)
                if not chunk:
                    _exit_why("stdin EOF (RNS closed the pipe)")
                    return 0
                if not _send_all(sock, chunk):
                    _exit_why("send failed / socket unwritable 30 s (hub gone or backpressured)")
                    return 0
            if sock in readable:
                try:
                    chunk = sock.recv(65535)
                except BlockingIOError:
                    chunk = None
                if chunk == b"":  # hub closed the connection
                    _exit_why("hub closed the connection")
                    return 0
                if chunk:
                    stdout.write(chunk)
                    stdout.flush()
    except (OSError, BrokenPipeError) as e:
        _exit_why(f"OSError/BrokenPipeError: {e}")
        return 0
    finally:
        try:
            sock.close()
        except OSError:
            pass
    return 0


def main():
    ap = argparse.ArgumentParser(description="NGP-FI LoRa bridge (Phase 3)")
    ap.add_argument("--hub", action="store_true")
    ap.add_argument("--endpoint", action="store_true")
    ap.add_argument("--uds", default=None, help="hub socket path")
    ap.add_argument("--seed", type=int, default=42)
    ap.add_argument("--stats", default=None, help="hub stats JSON path")
    args = ap.parse_args()
    if args.hub:
        if not args.uds:
            print("--hub requires --uds", file=sys.stderr)
            return 2
        Hub(args.uds, seed=args.seed, stats_path=args.stats).run()
        return 0
    if args.endpoint:
        if not args.uds:
            print("--endpoint requires --uds", file=sys.stderr)
            return 2
        return run_endpoint(args.uds)
    print("specify --hub or --endpoint", file=sys.stderr)
    return 2


if __name__ == "__main__":
    sys.exit(main())
