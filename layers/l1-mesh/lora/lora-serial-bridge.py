#!/usr/bin/env python3
"""NGP-FI LoRa serial bridge (Phase 3, real hardware).

The production counterpart of sim/mesh-simulator/lora_bridge.py: it
shuttles bytes between Reticulum's PipeInterface (stdin/stdout, HDLC
frames) and a serial LoRa HAT (/dev/ttyUSB0, SX1262 via a serial
adapter). Reticulum's PipeInterface spawns exactly this command — see
the rendered reticulum.conf:

    command = /usr/local/bin/ngpfi-lora-bridge --device /dev/ttyUSB0 --baud 115200

This bridge adds NO delay, loss, or framing of its own: the HAT and
the air interface are the link. (The sim bridge is the test stand-in
that applies the §9 LoRa model; swapping one for the other is the
config change the adapter test proves — ADR-005/ADR-014.)

Requires pyserial (pip install pyserial). No Reticulum import: the
bridge is transport-only, so a crash here cannot take RNS's identity
handling with it. Bytes are never logged.

Usage:
  ngpfi-lora-bridge --device /dev/ttyUSB0 [--baud 115200]
"""
import argparse
import os
import select
import sys


def main():
    ap = argparse.ArgumentParser(description="NGP-FI LoRa serial bridge (Phase 3)")
    ap.add_argument("--device", default="/dev/ttyUSB0")
    ap.add_argument("--baud", type=int, default=115200)
    args = ap.parse_args()

    try:
        import serial
    except ImportError:
        print("ngpfi-lora-bridge: pyserial is not installed (pip install pyserial)",
              file=sys.stderr)
        return 2
    try:
        ser = serial.Serial(args.device, args.baud, timeout=0.1)
    except Exception as e:
        print(f"ngpfi-lora-bridge: cannot open {args.device}: {e}", file=sys.stderr)
        return 1

    stdin_fd = sys.stdin.buffer.fileno()
    stdout = sys.stdout.buffer
    ser_fd = ser.fileno()
    try:
        while True:
            readable, _, _ = select.select([stdin_fd, ser_fd], [], [], 0.5)
            if stdin_fd in readable:
                chunk = os.read(stdin_fd, 65535)
                if not chunk:
                    return 0
                ser.write(chunk)
            if ser_fd in readable:
                chunk = ser.read(65535)
                if chunk:
                    stdout.write(chunk)
                    stdout.flush()
    except (OSError, BrokenPipeError):
        return 0
    finally:
        try:
            ser.close()
        except Exception:
            pass
    return 0


if __name__ == "__main__":
    sys.exit(main())
