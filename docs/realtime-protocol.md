# Realtime Protocol

Seatd realtime is a delivery layer for committed operational events. PostgreSQL and the HTTP APIs remain the source of truth.

The endpoint, header, sync recovery, and metrics contracts are defined in
`packages/api-contract/openapi/seatd.v1.json`. Committed operational event
compatibility and event type names are defined in
`packages/event-schema/schemas/v1/operational-event.schema.json`.

## Authentication

Clients connect with an HTTP WebSocket upgrade:

`GET /v1/realtime`

Clients authenticate with `Authorization: Bearer <device credential>`, using the
credential issued when the device was paired. The same rule covers the sync
endpoints. The credential must belong to a trusted device that is assigned to a
location and allowed to read operations. It also decides the organisation and
location: `X-Seatd-*` headers sent beside it are ignored.

In staging and production, a request without a device credential is refused with
`401 unauthorized`, whatever headers it carries. Access tokens are not accepted
in URLs.

The gateway rechecks connected devices every 5 seconds and closes the connections
of any that have been revoked. Reconnecting then fails with `401 unauthorized`.
If the check cannot reach the database, connections stay open until a later check
succeeds.

When `SEATD_ENV` is `local` or `test`, clients may instead identify themselves
with these headers. They carry IDs rather than secrets, so they are a development
convenience and not authentication:

- `X-Seatd-Organisation-ID`
- `X-Seatd-Location-ID`
- `X-Seatd-Actor-Ref`
- `X-Seatd-Device-ID`

A header-based connection still needs a trusted device for the
organisation/location, and an actor with `operations.read` through a location or
organisation membership.

## Message

Messages describe concrete events, not generic refresh hints:

```json
{
  "type": "table.occupied",
  "eventId": "11111111-1111-1111-1111-111111111111",
  "organisationId": "22222222-2222-2222-2222-222222222222",
  "locationId": "33333333-3333-3333-3333-333333333333",
  "entityType": "table",
  "entityId": "44444444-4444-4444-4444-444444444444",
  "version": 27,
  "occurredAt": "2026-08-29T10:30:00Z",
  "data": {
    "tableId": "44444444-4444-4444-4444-444444444444",
    "status": "occupied"
  }
}
```

Delivery is scoped to a location. Clients must ignore duplicate events by `eventId` and ignore stale entity updates by comparing `version`.

## Recovery

On reconnect:

1. Authenticate with the same device credential.
2. Call `GET /v1/sync/location-snapshot` to load authoritative tables, active assists, and a cursor.
3. Subscribe to `GET /v1/realtime`.
4. Process only events newer than the snapshot cursor.

If a client has an older cursor and does not need a full snapshot, it can call:

`GET /v1/sync/events?after=<cursor>&limit=200`

The cursor is opaque to clients. Responses include the next cursor.

## Metrics

The realtime service exposes a JSON metrics snapshot at
`GET /v1/realtime/metrics`. Its response shape is defined in OpenAPI as
`RealtimeMetricsResponse`.

## Backpressure

Each connection has a bounded outbound queue. If the queue fills, the gateway closes that connection and increments the backpressure metric. The client must reconnect and reconcile through the snapshot or events API.

## Heartbeat

The gateway sends WebSocket ping frames on a fixed interval. Clients should respond with pong frames and reconnect if the connection becomes unhealthy.

## Conflict Handling

Offline commands must submit `expectedVersion`. The API returns `version_conflict` with the current version details when another device has already changed the entity. Clients then reconcile through snapshot/events and re-evaluate pending commands.
