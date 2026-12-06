#!/usr/bin/env python3
"""Validate a rendered meshtastic-channel.yaml with the REAL Meshtastic
protobuf definitions (Phase 3 adapter test).

Usage:
  <meshtastic-python> meshtastic_validate.py <channel-yaml> <psk-base64-file>
The YAML's `psk: <see ...>` placeholder is replaced with the supplied
base64 PSK (exactly what install-mbn.sh does from the 0600 secrets
file), then real ChannelSettings + LoRaConfig protobufs are built from
the values and serialized. Exit 0 = valid; exit 1 = invalid (named).
"""
import base64
import sys

import yaml
from meshtastic.protobuf import channel_pb2, config_pb2


def main():
    if len(sys.argv) != 3:
        print("usage: meshtastic_validate.py <channel-yaml> <psk-base64-file>", file=sys.stderr)
        return 2
    with open(sys.argv[1]) as f:
        doc = yaml.safe_load(f)
    with open(sys.argv[2]) as f:
        psk_b64 = f.read().strip()
    try:
        psk = base64.b64decode(psk_b64, validate=True)
    except Exception as e:
        print(f"INVALID: PSK is not valid base64: {e}")
        return 1
    if len(psk) not in (0, 16, 32):
        print(f"INVALID: PSK is {len(psk)} bytes (Meshtastic wants 0, 16 or 32)")
        return 1

    cs_doc = doc.get("channel_settings") or {}
    lora_doc = doc.get("lora_config") or {}
    try:
        cs = channel_pb2.ChannelSettings()
        cs.channel_num = int(cs_doc.get("channel_num", 0))
        cs.psk = psk
        cs.name = str(cs_doc.get("name", ""))
        cs.uplink_enabled = bool(cs_doc.get("uplink_enabled", False))
        cs.downlink_enabled = bool(cs_doc.get("downlink_enabled", False))
        cs_bytes = cs.SerializeToString()
    except Exception as e:
        print(f"INVALID: ChannelSettings failed: {e}")
        return 1
    try:
        lc = config_pb2.Config.LoRaConfig()
        lc.use_preset = bool(lora_doc.get("use_preset", True))
        preset = str(lora_doc.get("modem_preset", ""))
        lc.modem_preset = getattr(config_pb2.Config.LoRaConfig.ModemPreset, preset)
        region = str(lora_doc.get("region", ""))
        lc.region = getattr(config_pb2.Config.LoRaConfig.RegionCode, region)
        lc.hop_limit = int(lora_doc.get("hop_limit", 3))
        lc.tx_power = int(lora_doc.get("tx_power", 20))
        lc.channel_num = int(lora_doc.get("channel_num", 0))
        lc_bytes = lc.SerializeToString()
    except Exception as e:
        print(f"INVALID: LoRaConfig failed: {e}")
        return 1
    print(f"meshtastic OK: ChannelSettings({len(cs_bytes)} bytes, name={cs.name!r}, "
          f"psk={len(psk)} bytes) LoRaConfig({len(lc_bytes)} bytes, "
          f"preset={preset}, region={region})")
    return 0


if __name__ == "__main__":
    sys.exit(main())
