# Integration Authority Rules

Seatd integrations translate vendor records into canonical Seatd operations. Core domain code must not branch on vendor names.

## Table Occupancy

- POS-originated table occupied and available states may open or clear Seatd table sessions only through the operations command service.
- Seatd remains the source of record for command idempotency, session versions, operational events, and outbox fanout.
- Manual Seatd actions are allowed while an integration is connected. Later reconciliation records conflicts instead of blindly overwriting ambiguous state.

## Assists

- Seatd is authoritative for assist requests and assist lifecycle state.
- If a POS state conflicts with a table that has an unresolved assist, live webhooks, webhook replays, and reconciliation all leave the table unchanged and record an `ambiguous_conflict` discrepancy for operator review.
- A held webhook stays in the inbox as `skipped` and can be replayed once the assist is resolved.

## Auto-Correction

- Safe auto-correction is limited to mapped table occupancy mismatches with no active pending or acknowledged assist.
- A conflict keeps one discrepancy for each external table while it lasts. Later sightings update `lastSeenAt` instead of adding entries.
- An operator with `integrations.manage` can resolve a discrepancy. That records the review and does not change the table. Reconciliation leaves it resolved while the conflict is unchanged; a different conflict or a new POS event for the table opens it again.
- When Seatd and the POS agree again, Seatd closes the discrepancy itself and keeps it in the list.
- Unmapped tables, invalid webhooks, vendor outages, and ambiguous conflicts stay visible in integration health surfaces.

## Reference POS

- `reference_pos` uses HMAC-SHA256 signatures from `SEATD_REFERENCE_POS_WEBHOOK_SECRET`.
- Local development defaults to `reference-pos-local-secret` when the env var is not set.
- Reconciliation fetches deterministic external table states from the connection `config.referenceTables` payload.
