# Infrastructure

Local and deployed infrastructure definitions belong here. Phase 1 intentionally
does not add NATS, Redis/Valkey, ClickHouse, Temporal, or Kubernetes.

`deploy/` deploys the API, worker and realtime services to one Linux server. See
the [deployment runbook](../ops/runbooks/deployment.md).
