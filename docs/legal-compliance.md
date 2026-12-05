# Legal Compliance — NGP-FI

> **Status: Phase 0 scope stub.** This is a compliance checklist, not legal
> advice. Operators must verify jurisdiction-specific rules before
> deployment and consult counsel where a filing or authorization is needed.

## Resale

- Resale of a residential ISP line is **not permitted** and is out of scope.
- `ngpfi validate` **fails** if a config declares `resale: true` without
  a populated `legal.authorization_ref`.
- Serving third parties lawfully generally requires an authorized
  enterprise uplink (e.g. DePIN / community gateway) or a non-profit/co-op
  structure with counsel review.

## Spectrum (US)

| Area | Requirement |
|---|---|
| Part 15 unlicensed | Use certified HaLow/LoRa hardware only |
| TVWS | Register with the TVWS database for channel allocation |
| CBRS | Register with SAS if CBRS spectrum is used |
| Other jurisdictions | Verify local unlicensed rules before transmitting |

## Subscriber service

- Possible filings depending on jurisdiction and structure; co-op /
  non-profit models are the intended vehicle for community service.
- Keep records of authorizations in the deployment config
  (`legal.authorization_ref`).

## Data protection

- Encryption at rest + in transit (Reticulum E2E, WireGuard overlay).
- Local services keep user data on the mesh; no paid cloud service is
  required for core function.
- DTN bundles are stored on the gateway queue directory; operators are
  responsible for retention and deletion per local law.

## Startup banner

The gateway prints a jurisdiction checklist reminder once at startup
(Phase 1 installer). Until then, this document is the reminder.
