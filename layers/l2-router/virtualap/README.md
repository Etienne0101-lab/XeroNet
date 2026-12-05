# L2 — VirtualAP

> **Status: Phase 1 — built.** hostapd/dnsmasq/nftables generators for
> rooted Android edge nodes. The templates under `templates/` are the
> single source of truth; `ngpfi render` embeds a byte-identical mirror
> of them (ADR-009) and emits the artifacts for every edge node:
> `hostapd.conf`, `dnsmasq.conf`, `split-dns.conf`, `nftables.rules`,
> `virtualap.profile`.
>
> - `generate.sh` — run `ngpfi render` for an edge config and copy the
>   VirtualAP artifacts into a target dir (handy on the phone).
> - Split DNS (§6.5): `split-dns.conf` is the interface-free dnsmasq
>   drop-in; `*.mesh.local` resolves from the service plane even with
>   every uplink down (proven by `tests/e2e/split-dns-and-uplink.py`).
> - The WPA passphrase is never rendered — it lives in the node secret
>   file (`/var/lib/ngpfi/secrets/wifi.passphrase`).

## Templates

| File | Renders as |
|---|---|
| `templates/hostapd.conf.tmpl` | `hostapd.conf` — SSID `NGP-FI-<node-id>`, WPA2, channel 6 |
| `templates/dnsmasq.conf.tmpl` | `dnsmasq.conf` — DHCP + split DNS for `wlan0` |
| `templates/split-dns.conf.tmpl` | `split-dns.conf` — DNS-only drop-in for `/etc/dnsmasq.d/` |
| `templates/nftables-edge.tmpl` | `nftables.rules` — default-deny inbound, DNS/DHCP for clients |
| `templates/virtualap.profile.tmpl` | `virtualap.profile` — node/hardware/services summary |
