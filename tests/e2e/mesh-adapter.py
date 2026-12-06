#!/usr/bin/env python3
"""NGP-FI e2e adapter test: mesh + overlay configs are the REAL
implementations' configs (Phase 3, ADR-005/ADR-014).

Proves the "config change only" adapter claim for every L1/L5 config
`ngpfi render` emits for an MBN, using each implementation's own
parser — never a reimplementation, never a hand-rolled grammar check
where a real parser exists:
  - reticulum.conf: parsed with RNS's own vendored configobj
    (RNS.vendor.configobj, the exact parser rnsd uses); every
    interface `type = X` is resolved to a real RNS.Interfaces class.
  - meshtastic-channel.yaml: the real Meshtastic protobufs
    (ChannelSettings + LoRaConfig) are built from the rendered values
    (PSK substituted from a generated 0600 secret, as the installer
    does) and serialized.
  - batman-adv.conf: every line matches batctl's command grammar
    (batctl itself is not installed in this sandbox — the grammar
    check is structural and says so; the OGM behaviour is proven by
    the mesh sim).
  - halow.conf: the `iw` mesh-point bring-up is present with the
    node's mesh IP.
  - gate-advertisement.conf: follows the uplink rule (mbn-01 true /
    mbn-02 false).
  - mesh-up.sh: parses cleanly under `sh -n` (syntax only, never run).
  - Adapter-swap claim: the ONLY hardware-dependent line in
    reticulum.conf is the PipeInterface command (the serial device);
    swapping that one line for the bridge endpoint is what the
    handshake test does — and it passes there.

Venvs: $NGPFI_RNS_VENV / ~/.local/share/ngpfi/rns-venv (else
/tmp/rns-venv, else provisioned) for RNS; $NGPFI_MESHTASTIC_VENV /
~/.local/share/ngpfi/meshtastic-venv (else /tmp/mesh-venv, else
provisioned) for Meshtastic. If either cannot be provisioned the test
SKIPs with exit code 2 and a plain reason.

Usage: python3 tests/e2e/mesh-adapter.py [--root REPO] [--bin PATH]
Exit 0: all checks pass. Exit 1: a check failed (named). Exit 2: a
required venv is unavailable (skip).
"""
import argparse
import base64
import os
import re
import secrets
import shutil
import subprocess
import sys
import tempfile

ROOT = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", ".."))
VALIDATE_MESHTASTIC = os.path.join(ROOT, "tests", "e2e", "meshtastic_validate.py")

BATCTL_GRAMMAR = re.compile(
    r"^batctl (if add \S+|gw_mode (server|off|client)|orig_interval \d+|"
    r"hop_penalty \d+|gw_sel_class \d+|multicast_mode [01])$")


def run(cmd, **kw):
    return subprocess.run(cmd, capture_output=True, text=True, timeout=kw.pop("timeout", 60), **kw)


def find_venv_python(env_var, persistent, ephemeral, package):
    """Locate (or provision) a venv python with `package` importable."""
    candidates = []
    if os.environ.get(env_var):
        candidates.append(os.path.join(os.environ[env_var], "bin", "python"))
    candidates.append(os.path.join(os.path.expanduser(persistent), "bin", "python"))
    candidates.append(os.path.join(ephemeral, "bin", "python"))
    for py in candidates:
        if os.path.isfile(py):
            r = run([py, "-c", f"import {package}"])
            if r.returncode == 0:
                print(f"{package} python: {py}")
                return py
    venv = os.path.expanduser(persistent)
    print(f"{package} not found — provisioning venv at {venv} (pip install {package})...")
    try:
        subprocess.run([sys.executable, "-m", "venv", venv], check=True,
                       capture_output=True, text=True, timeout=120)
        subprocess.run([os.path.join(venv, "bin", "pip"), "install", "--quiet", package],
                       check=True, capture_output=True, text=True, timeout=300)
    except (subprocess.CalledProcessError, subprocess.TimeoutExpired) as e:
        print(f"SKIP: could not provision the {package} venv: {e}")
        return None
    py = os.path.join(venv, "bin", "python")
    if run([py, "-c", f"import {package}"]).returncode != 0:
        print(f"SKIP: {package} venv provisioned but {package} still not importable")
        return None
    print(f"{package} python provisioned: {py}")
    return py


def check(name, ok, detail=""):
    print(f"[{'PASS' if ok else 'FAIL'}] {name}" + (f" — {detail}" if detail else ""))
    if not ok:
        raise AssertionError(f"check failed: {name} — {detail}")


def main():
    ap = argparse.ArgumentParser(description="NGP-FI mesh adapter test (Phase 3)")
    ap.add_argument("--root", default=None)
    ap.add_argument("--bin", default=None)
    args = ap.parse_args()
    root = args.root or ROOT
    ngpfi = args.bin or os.path.join(root, "bin", "ngpfi")
    if not os.path.isfile(ngpfi):
        print(f"SKIP: ngpfi binary not found at {ngpfi} — run `make build` first")
        return 2

    rns_python = find_venv_python("NGPFI_RNS_VENV", "~/.local/share/ngpfi/rns-venv",
                                  "/tmp/rns-venv", "RNS")
    if rns_python is None:
        return 2
    mesh_python = find_venv_python("NGPFI_MESHTASTIC_VENV",
                                   "~/.local/share/ngpfi/meshtastic-venv",
                                   "/tmp/mesh-venv", "meshtastic")
    if mesh_python is None:
        return 2

    tmp = tempfile.mkdtemp(prefix="ngpfi-mesh-adapter-")
    try:
        out_dir = os.path.join(tmp, "out")
        r = run([ngpfi, "render", os.path.join(root, "config", "examples", "three-node-mesh.yaml"),
                 "--out", out_dir])
        check("render three-node-mesh", r.returncode == 0, r.stderr.strip())

        # --- Reticulum: parse with RNS's own vendored configobj ---
        rns_check = (
            "import sys\n"
            "from RNS.vendor.configobj import ConfigObj\n"
            "import importlib\n"
            "path = sys.argv[1]\n"
            "node = sys.argv[2]\n"
            "cfg = ConfigObj(path)\n"
            "assert cfg['reticulum']['enable_transport'] == 'yes', 'enable_transport'\n"
            "assert cfg['reticulum']['instance_name'] == node, 'instance_name'\n"
            "ifaces = cfg['interfaces']\n"
            "assert 'LoRa Pipe Interface' in ifaces, 'missing LoRa Pipe Interface'\n"
            "assert 'Mesh UDP Interface' in ifaces, 'missing Mesh UDP Interface'\n"
            "for name, section in ifaces.items():\n"
            "    typ = section['type']\n"
            "    mod = importlib.import_module('RNS.Interfaces.' + typ)\n"
            "    assert hasattr(mod, typ), f'{typ} is not a real RNS interface class'\n"
            "    assert section.get('enabled', 'no') == 'yes', f'{name} not enabled'\n"
            "pipe = ifaces['LoRa Pipe Interface']\n"
            "assert '/dev/ttyUSB0' in pipe['command'], 'pipe command must reference the serial HAT'\n"
            "udp = ifaces['Mesh UDP Interface']\n"
            "assert udp['device'] == 'bat0' and udp['port'] == '4242', 'UDP over bat0:4242'\n"
            "print('RNS config OK for ' + node)\n"
        )
        for node in ("mbn-01", "mbn-02"):
            conf = os.path.join(out_dir, node, "reticulum.conf")
            r = run([rns_python, "-c", rns_check, conf, node])
            check(f"reticulum.conf for {node} parses under RNS's own parser",
                  r.returncode == 0, (r.stdout + r.stderr).strip()[-300:])
            # The adapter-swap claim: the serial device is the ONLY
            # hardware-dependent line in the whole file.
            with open(conf) as f:
                text = f.read()
            hw_lines = [ln for ln in text.splitlines() if "/dev/" in ln]
            check(f"reticulum.conf for {node}: exactly one hardware-dependent line",
                  len(hw_lines) == 1 and "command = " in hw_lines[0], str(hw_lines))

        # --- Meshtastic: real protobufs from the rendered values ---
        psk = base64.b64encode(secrets.token_bytes(32)).decode()
        psk_file = os.path.join(tmp, "meshtastic.psk")
        with open(psk_file, "w") as f:
            f.write(psk)
        os.chmod(psk_file, 0o600)
        for node in ("mbn-01", "mbn-02"):
            yaml_path = os.path.join(out_dir, node, "meshtastic-channel.yaml")
            with open(yaml_path) as f:
                text = f.read()
            check(f"meshtastic-channel.yaml for {node} references the PSK by path only",
                  "psk: <see /var/lib/ngpfi/secrets/meshtastic.psk>" in text)
            r = run([mesh_python, VALIDATE_MESHTASTIC, yaml_path, psk_file])
            check(f"meshtastic-channel.yaml for {node} builds real protobufs",
                  r.returncode == 0, (r.stdout + r.stderr).strip()[-300:])

        # --- BATMAN-adv: every line matches batctl's command grammar ---
        # (batctl is not installed in this sandbox, so this is a
        # structural grammar check — stated plainly, not dressed up as
        # a batctl run. The OGM behaviour is proven by the mesh sim.)
        for node in ("mbn-01", "mbn-02"):
            with open(os.path.join(out_dir, node, "batman-adv.conf")) as f:
                lines = [ln.strip() for ln in f
                         if ln.strip() and not ln.strip().startswith("#")]
            bad = [ln for ln in lines if not BATCTL_GRAMMAR.match(ln)]
            check(f"batman-adv.conf for {node}: every line is a valid batctl command",
                  not bad, f"bad lines: {bad}")
            check(f"batman-adv.conf for {node} adds halow0 to the mesh",
                  "batctl if add halow0" in lines, str(lines))

        # --- HaLow: `iw` mesh-point bring-up with the node's mesh IP ---
        for node, want_ip in (("mbn-01", "10.20.0.2/16"), ("mbn-02", "10.20.0.3/16")):
            with open(os.path.join(out_dir, node, "halow.conf")) as f:
                text = f.read()
            check(f"halow.conf for {node} brings up the mesh point at {want_ip}",
                  "iw dev halow0 mesh join ngpfi-mesh" in text
                  and f"mesh_ip: {want_ip}" in text, text[:200])

        # --- Gate advertisement follows the uplink rule ---
        with open(os.path.join(out_dir, "mbn-01", "gate-advertisement.conf")) as f:
            g1 = f.read()
        with open(os.path.join(out_dir, "mbn-02", "gate-advertisement.conf")) as f:
            g2 = f.read()
        check("mbn-01 (uplink) advertises: gate_advertise true, gw_mode server",
              "gate_advertise: true" in g1 and "batman_gw_mode: server" in g1, g1)
        check("mbn-02 (no uplink) does not advertise: gate_advertise false, gw_mode off",
              "gate_advertise: false" in g2 and "batman_gw_mode: off" in g2, g2)

        # --- mesh-up.sh parses cleanly (syntax only, never executed) ---
        for node in ("mbn-01", "mbn-02"):
            script = os.path.join(out_dir, node, "mesh-up.sh")
            r = run(["sh", "-n", script])
            check(f"mesh-up.sh for {node} parses (sh -n)", r.returncode == 0, r.stderr.strip())

        print("\nMESH ADAPTER PASS: rendered configs are the real implementations' "
              "configs (RNS parse + Meshtastic protobufs + batctl grammar + iw bring-up)")
        return 0
    except AssertionError as e:
        print(f"\nMESH ADAPTER FAIL: {e}")
        return 1
    finally:
        shutil.rmtree(tmp, ignore_errors=True)


if __name__ == "__main__":
    sys.exit(main())
