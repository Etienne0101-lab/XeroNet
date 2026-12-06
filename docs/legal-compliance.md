# Legal Compliance — NGP-FI

> **Status: Phase 6.** This is a compliance checklist, not legal
> advice. Operators must verify jurisdiction-specific rules before
> deployment and consult counsel where a filing or authorization is needed.
> Content verified accurate against the built system in Phase 6.

## Resale

- Resale of a residential ISP line is **not permitted** and is out of scope.
- `ngpfi validate` **fails** if a config declares `resale: true` without
  a populated `legal.authorization_ref`.
- Serving third parties lawfully generally requires an authorized
  enterprise uplink (e.g. DePIN / community gateway) or a non-profit/co-op
  structure with counsel review.

## NYC Mesh / public free Wi-Fi (optimizer, Phase 2 — ADR-012)

The optimizer treats NYC Mesh community nodes (nycmesh.net) and NYC
public free Wi-Fi (e.g. LinkNYC kiosks) as a **P1-class source
alongside DePIN**. It wins the P1 path when its score beats the DePIN
reference of 70, or whenever DePIN is down. Strict priority (R3) and
hysteresis (R4) still apply to the P1 tier as a whole.

- **Client use only, per each network's terms.** The gateway joins
  these networks as an ordinary client, exactly as a phone or laptop
  would. It does not resell the connection, does not share it beyond
  the mesh it serves under its own authorizations, and does not claim
  any partnership with, or endorsement by, NYC Mesh, the City of New
  York, LinkNYC, or any other network operator. NYC Mesh nodes are
  community-operated: a node's availability, bandwidth, and terms are
  the node's operator's; check nycmesh.net and the node's own terms
  before relying on it.
- **Captive portals are never bypassed.** A portal-present network
  never carries traffic. The operator completes the authentication
  (browser/phone) and records it with
  `ngpfi optimizer portal-clear <network-id>`; the daemon re-verifies
  with an HTTP 204 check before the network becomes eligible. No
  credentials are used, stored, or hardcoded by NGP-FI.
- **Automated re-auth** is allowed ONLY with operator-supplied
  credentials referenced via a secret file
  (`uplink.optimizer.credentials_secret`, path only, 0600, never in
  config or artifacts) AND only where the network's terms permit
  client use. `ngpfi validate` warns when `portal_auto_auth` is set
  without a credentials secret file. Automated re-auth is off by
  default.
- **Resale:** resale of a residential line without authorization is
  out of scope (see Resale above). Reselling a free public Wi-Fi
  connection is not permitted under any of these networks' terms and
  is not a supported configuration: `ngpfi validate` fails on
  `resale: true` without `legal.authorization_ref`, and no
  authorization can make reselling a free network lawful — do not
  configure it.
- **No unauthorized access.** The optimizer only joins networks the
  operator has provisioned (network blocks in the operator's secret
  file) or open networks offered for public client use. It never
  probes, joins, or attempts to authenticate to a private network,
  and it never uses anyone else's credentials.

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

## Jurisdiction checklist reminder

There is no printed startup banner. The gateway's rendered
artifacts include a jurisdiction checklist reminder as
`jurisdiction-note.txt`, installed under `/etc/ngpfi/` by
`ngpfi apply` (Phase 1 installer). Read it — and this document —
before serving anyone: resale authorization, spectrum rules, and
the NYC Mesh / public Wi-Fi terms above.
