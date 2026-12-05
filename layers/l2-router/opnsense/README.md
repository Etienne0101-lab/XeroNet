# L2 — OPNsense

> **Status: Phase 1 — built.** config.xml templates (alternate gateway
> target, ADR-003). `ngpfi render --target opnsense` emits
> `opnsense/config.xml` instead of the UCI bundle: interfaces,
> default-deny WAN filter, and the dnsmasq domain override that
> implements split DNS (§6.5). Import via the web UI (System >
> Configuration > Restore) or `configctl`.
>
> The template under `templates/` is the single source of truth;
> `ngpfi render` embeds a byte-identical mirror (ADR-009). The rendered
> file is well-formed XML (asserted by the render tests).
