# Changelog

## 0.2.3

<!-- candidate: 717e09b83d4cf91a83733b388b59709b50120d05 sha256:f1d9b2d4cd5045b0e18b34be410d787543a6b15b03272b5900be7c21e41d4dc4 -->

### Changes

- Include the Custom Metrics HTTPS endpoint in readiness checks so Kubernetes can wait for the adapter to serve metric requests. The HTTPS, Kubernetes API, and Redis checks run in parallel under a shared 2-second deadline. [PR #12](https://github.com/anyflow/activescale/pull/12)
- Guard against metrics expiring between Envoy reports and excessive summary logging. Metric TTL values below 10 seconds fall back to 20 seconds, and summary intervals below 5 seconds fall back to 30 seconds. Activescale logs a startup warning when it uses a fallback. [PR #13](https://github.com/anyflow/activescale/pull/13)
- Preserve the Envoy snapshot timestamp in Custom Metrics responses so clients can see how old an aggregate is. Each aggregate uses its oldest contributing sample timestamp. [PR #15](https://github.com/anyflow/activescale/pull/15)
- Document that Activescale ignores HPA metric label selectors and that setting a positive Envoy `batch_size` can split a snapshot and undercount a Pod's metric. [PR #14](https://github.com/anyflow/activescale/pull/14) · [PR #18](https://github.com/anyflow/activescale/pull/18)

### Validation

The candidate passed Go tests and built for Linux amd64 and arm64. On home-platform Core i3 with standalone Valkey, the HTTP Proxy and Upstream each scaled from one to five Ready Pods and back to one. The TCP Proxy followed the same scaling pattern. Every scaled Pod reported a positive metric under load and a zero value afterward. Fortio completed 2,640 HTTP requests and 28,800 TCP echo operations without errors. Repeated metric reads preserved the sample timestamp until a newer sample arrived. [Candidate build](https://github.com/anyflow/activescale/actions/runs/47592108435) · [HTTP test](https://github.com/anyflow/home-platform/pull/28) · [TCP test](https://github.com/anyflow/home-platform/pull/31)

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
