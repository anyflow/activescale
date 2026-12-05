# Changelog

## 0.2.2

<!-- candidate: 216f509fd284a6beb68d451add20e1dfec04e39b sha256:2deb01a2cc6427a13acc8c8d55f3aaecc870ef7984c1719db2580373e901ea69 -->

### Upgrade notes

Redis metric keys now use `<context>:<pod>.<namespace>:<metric>`. During a rolling upgrade, replicas on different versions read and write different keys. Fresh Envoy samples populate the new keys. [PR #6](https://github.com/anyflow/activescale/pull/6)

### Changes

- Preserve dotted Pod names when extracting Pod identity from Envoy node IDs. [PR #6](https://github.com/anyflow/activescale/pull/6)
- Batch metric lookups with `MGET` on standalone Redis and parallel pipelines on Redis Cluster. [PR #8](https://github.com/anyflow/activescale/pull/8)
- Rotate long-lived Envoy metrics connections so new Activescale replicas can receive streams after scaling. [PR #9](https://github.com/anyflow/activescale/pull/9)
- Update the Go toolchain and dependencies, including Kubernetes, Redis, and OpenTelemetry libraries. [PR #4](https://github.com/anyflow/activescale/pull/4) · [PR #5](https://github.com/anyflow/activescale/pull/5) · [PR #7](https://github.com/anyflow/activescale/pull/7)

### Validation

HTTP and TCP HPA scale-out and scale-in passed on [home-platform](https://github.com/anyflow/home-platform) with standalone Valkey. Metrics collection continued during the adapter scale-out test. `govulncheck` reported zero findings in the candidate image's Linux amd64 and arm64 Go binaries.
