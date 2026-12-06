#!/usr/bin/env python3
"""NGP-FI radio emulator (spec §9) — Phase 1.

Userspace UDP proxy impersonating HaLow, LoRa, and cellular links with
configurable bandwidth / latency / loss. Phase 1 implements the proxy loop:
datagrams received on --listen are delayed/dropped per the profile model
and forwarded to --forward; replies come back to the sender. The proxy is
the same interface the failover daemon and the e2e test drive — swapping
it for a real radio is a config change only (ADR-005).

Profiles:
  halow    2-10 Mbps,   5-20 ms,   0-2% loss   (802.11ah + BATMAN-adv hop)
  lora     ~1 kbps,     1-30 s,    5-20% loss  (SX1262 / Meshtastic flooding)
  cellular 5-50 Mbps,   30-80 ms,  0-1% loss   (NAT'd uplink, injectable outages)
  nycmesh-wifi 10-50 Mbps, 10-40 ms, 0-3% loss (NYC Mesh node, Phase 2)
  linknyc  5-20 Mbps,   20-60 ms,  0-2% loss   (LinkNYC kiosk, Phase 2)

Usage:
  python3 emulator.py --self-test
  python3 emulator.py --profile cellular --listen 127.0.0.1:9001 --forward 127.0.0.1:9002 [--seed 42] [--duration 30] [--count 10]
"""
import argparse
import random
import select
import socket
import sys
import time

PROFILES = {
    "halow": {"bandwidth_kbps": (2000, 10000), "latency_ms": (5, 20), "loss_pct": (0, 2)},
    "lora": {"bandwidth_kbps": (1, 1), "latency_ms": (1000, 30000), "loss_pct": (5, 20)},
    "cellular": {"bandwidth_kbps": (5000, 50000), "latency_ms": (30, 80), "loss_pct": (0, 1)},
    # Phase 2: emulated NYC free Wi-Fi uplinks (ADR-012). Variable
    # bandwidth/latency per the fault injector's per-network degrade.
    "nycmesh-wifi": {"bandwidth_kbps": (10000, 50000), "latency_ms": (10, 40), "loss_pct": (0, 3)},
    "linknyc": {"bandwidth_kbps": (5000, 20000), "latency_ms": (20, 60), "loss_pct": (0, 2)},
}


def validate_profile(name):
    """Return (profile, errors). A profile is invalid if any range is inverted."""
    p = PROFILES.get(name)
    if p is None:
        return None, [f"unknown profile {name!r} (want one of {sorted(PROFILES)})"]
    errs = []
    for key, (lo, hi) in p.items():
        if lo > hi:
            errs.append(f"{name}.{key}: range inverted ({lo} > {hi})")
        if lo < 0:
            errs.append(f"{name}.{key}: negative lower bound ({lo})")
    return p, errs


def should_drop(loss_pct, rng=None):
    """Loss model: drop a packet with probability loss_pct/100."""
    rng = rng or random
    return rng.random() * 100 < loss_pct


def transit_time_ms(profile, size_bytes, rng=None):
    """Modelled one-way transit time for a packet of size_bytes."""
    rng = rng or random
    lo, hi = profile["latency_ms"]
    latency = rng.uniform(lo, hi)
    bw_lo, bw_hi = profile["bandwidth_kbps"]
    bw = rng.uniform(bw_lo, bw_hi)
    # serialization delay: bytes -> bits -> ms at kbps
    serial_ms = (size_bytes * 8) / max(bw, 0.001)
    return latency + serial_ms


def _parse_hostport(s):
    host, port = s.rsplit(":", 1)
    return host, int(port)


def _send(sock, data, addr):
    """Send a datagram; addr None means a connected socket (send())."""
    if addr:
        sock.sendto(data, addr)
    else:
        sock.send(data)


def _proxy_loop(profile, listen_sock, up_sock, forward_addr, rng=None, duration=None, max_packets=None):
    """Proxy packet pipeline (Phase 1).

    Datagrams arriving on `listen_sock` are dropped per the profile loss
    model or delivered to `forward_addr` via `up_sock` after the modelled
    transit delay; replies from `up_sock` come back to the last sender
    after the same treatment. `forward_addr` None means `up_sock` is a
    connected socket (AF_UNIX socketpair in tests). Returns
    (forwarded, dropped). A failed send counts as a dropped packet --
    the loop never crashes on a dead peer.
    """
    rng = rng or random
    listen_sock.setblocking(False)
    up_sock.setblocking(False)
    pending = []  # (deliver_at, data, which, dest_addr)
    client_addr = None
    client_known = False  # recvfrom on a connected socket returns addr None; track separately
    forwarded = dropped = 0
    started = time.monotonic()
    while True:
        now = time.monotonic()
        if duration is not None and now - started >= duration:
            break
        if max_packets is not None and forwarded >= max_packets:
            break
        readable, _, _ = select.select([listen_sock, up_sock], [], [], 0.01)
        for sock in readable:
            data, addr = sock.recvfrom(65535)
            loss_lo, loss_hi = profile["loss_pct"]
            loss = rng.uniform(loss_lo, loss_hi)
            if should_drop(loss, rng):
                dropped += 1
                continue
            delay = transit_time_ms(profile, len(data), rng) / 1000.0
            if sock is listen_sock:
                client_addr = addr
                client_known = True
                pending.append((time.monotonic() + delay, data, "up", forward_addr))
            else:
                if not client_known:
                    continue
                pending.append((time.monotonic() + delay, data, "client", client_addr))
        now = time.monotonic()
        due, pending = [p for p in pending if p[0] <= now], [p for p in pending if p[0] > now]
        for _, data, which, dest in due:
            try:
                _send(up_sock if which == "up" else listen_sock, data, dest)
                forwarded += 1
            except OSError:
                dropped += 1
    return forwarded, dropped


def run_proxy(profile, listen, forward, rng=None, duration=None, max_packets=None):
    """UDP proxy loop (Phase 1): bind --listen, forward to --forward.

    Thin wrapper over _proxy_loop; returns (forwarded, dropped).
    """
    listen_sock = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    listen_sock.bind(_parse_hostport(listen))
    up_sock = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    try:
        return _proxy_loop(profile, listen_sock, up_sock, _parse_hostport(forward),
                           rng=rng, duration=duration, max_packets=max_packets)
    finally:
        listen_sock.close()
        up_sock.close()


def self_test():
    import random as _r
    import threading
    rng = _r.Random(42)
    for name in PROFILES:
        p, errs = validate_profile(name)
        assert not errs, f"{name}: {errs}"
    _, errs = validate_profile("bogus")
    assert errs, "unknown profile must be rejected"
    # LoRa must be orders of magnitude slower than HaLow (model sanity).
    lora = PROFILES["lora"]
    halow = PROFILES["halow"]
    t_lora = transit_time_ms(lora, 220, rng)
    t_halow = transit_time_ms(halow, 220, rng)
    assert t_lora > 100 * t_halow, f"LoRa ({t_lora:.0f} ms) not >> HaLow ({t_halow:.2f} ms)"
    # Loss model: 0% never drops, 100% always drops.
    assert not should_drop(0, rng)
    assert should_drop(100, rng)
    # ~20% loss over a large sample lands within tolerance.
    drops = sum(1 for _ in range(10000) if should_drop(20, rng))
    assert 1700 < drops < 2300, f"loss model off: {drops}/10000 at 20%"
    # Proxy loop: a datagram sent through a lossless halow-shaped proxy to
    # an echo peer comes back. The pipeline runs over AF_UNIX socketpairs
    # here: this sandbox blocks UDP sendto (EPERM), so the test injects
    # connected datagram sockets into _proxy_loop -- the same loop
    # run_proxy drives over UDP on a real host. No mocks: real sockets,
    # real select loop, real delay/loss model.
    client_sock, proxy_listen = socket.socketpair(socket.AF_UNIX, socket.SOCK_DGRAM)
    proxy_up, echo_sock = socket.socketpair(socket.AF_UNIX, socket.SOCK_DGRAM)
    stop = threading.Event()

    def echo_loop():
        echo_sock.settimeout(0.2)
        while not stop.is_set():
            try:
                data, _ = echo_sock.recvfrom(65535)
            except socket.timeout:
                continue
            echo_sock.send(data)

    threading.Thread(target=echo_loop, daemon=True).start()
    lossless = {"bandwidth_kbps": (10000, 10000), "latency_ms": (5, 5), "loss_pct": (0, 0)}
    stats = {}

    def run_loop():
        stats["r"] = _proxy_loop(lossless, proxy_listen, proxy_up, None,
                                 rng=_r.Random(7), duration=5, max_packets=2)

    proxy = threading.Thread(target=run_loop, daemon=True)
    proxy.start()
    time.sleep(0.2)  # let the proxy loop start
    client_sock.settimeout(3)
    client_sock.send(b"ngpfi-proxy-ping")
    try:
        data, _ = client_sock.recvfrom(65535)
    finally:
        stop.set()
        client_sock.close()
        echo_sock.close()
    assert data == b"ngpfi-proxy-ping", f"proxy echo mismatch: {data!r}"
    proxy.join(timeout=6)
    print("radio-emulator: self-test OK")
    return 0


def main():
    ap = argparse.ArgumentParser(description="NGP-FI radio emulator (Phase 1)")
    ap.add_argument("--profile", choices=list(PROFILES), default="halow")
    ap.add_argument("--listen", default="127.0.0.1:9001")
    ap.add_argument("--forward", default="127.0.0.1:9002")
    ap.add_argument("--seed", type=int, default=None, help="RNG seed (deterministic loss/latency)")
    ap.add_argument("--duration", type=float, default=None, help="stop after N seconds")
    ap.add_argument("--count", type=int, default=None, help="stop after N forwarded packets")
    ap.add_argument("--self-test", action="store_true")
    args = ap.parse_args()
    if args.self_test:
        return self_test()
    profile, errs = validate_profile(args.profile)
    if errs:
        print("invalid profile:", "; ".join(errs), file=sys.stderr)
        return 2
    rng = random.Random(args.seed) if args.seed is not None else random
    print(f"radio-emulator: profile={args.profile} listen={args.listen} forward={args.forward}")
    forwarded, dropped = run_proxy(profile, args.listen, args.forward, rng=rng,
                                   duration=args.duration, max_packets=args.count)
    print(f"radio-emulator: stopped (forwarded={forwarded} dropped={dropped})")
    return 0


if __name__ == "__main__":
    sys.exit(main())
