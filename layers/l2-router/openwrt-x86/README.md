# L2 — OpenWrt x86

> **Status: Phase 1 — built.** Gateway image build + UCI templates
> (primary target, ADR-003). `ngpfi render` emits the UCI bundle
> (`openwrt-uci/network`), the first-boot defaults script
> (`uci-defaults/50-ngpfi`), the image build notes
> (`openwrt-image/README`), and — only when the gateway config declares
> a `wlan` interface — the wireless client bundle
> (`openwrt-uci/wireless`, disabled by default) and
> `wpa_supplicant-wlan.conf` (optimizer uplink, Phase 2, ADR-012).
>
> The templates under `templates/` are the single source of truth;
> `ngpfi render` embeds a byte-identical mirror (ADR-009).

## Image build

1. Download the x86_64 Image Builder for the target OpenWrt release
   and verify its checksum against the release checksums file.
2. `make image PROFILE=generic PACKAGES="nftables dnsmasq ip-full curl ca-bundle kmod-mac80211 wpa-supplicant"`
3. Flash the resulting combined-ext4 image (`dd`) and boot it.
4. Run `installers/install-gateway.sh --config <config>` on first boot
   (or with `--image <file> [--image-sha256 <hex>]` to verify the image
   first — the installer verifies, never flashes).
5. The UCI bundle applies at first boot via `/etc/uci-defaults/50-ngpfi`;
   later config changes need only a re-render + re-apply, no rebuild.

## Templates

| File | Renders as |
|---|---|
| `templates/network.uci.tmpl` | `openwrt-uci/network` — wan/lan/mesh/mgmt (+wlan) |
| `templates/wireless.uci.tmpl` | `openwrt-uci/wireless` — sta client, disabled |
| `templates/wpa_supplicant.conf.tmpl` | `wpa_supplicant-wlan.conf` — Debian-style gateway |
| `templates/nftables-gateway.tmpl` | `nftables.rules` — default-deny, DNS from mesh/LAN |
