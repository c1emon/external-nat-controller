External NAT Controller publishes Kubernetes LoadBalancer Services through a single OPNsense gateway. It supports IPv4 and IPv6 DNAT, direct IPv6 firewall access, and optional VIP reservations with incus-lb-controller v0.4.0.

## Changes in 1.1.0

- The Helm chart prefers separate nodes for two replicas and supports native scheduling, resource and rollout settings. On two eligible nodes, hard host anti-affinity requires room for an extra replica or a rollout that temporarily allows one unavailable replica.
- Use a dedicated chart-managed or pre-existing ServiceAccount. Changing `serviceAccount.create` to `false` on an existing release can delete the account Helm previously owned. Verify identity continuity before switching.
- `kubectl ext-nat claim status` reports policy, snapshot, live Claim and gateway observations without reading Secrets. An empty list or a `none` marker alone cannot confirm that Claim access can be revoked.

## Compatibility and validation

Gateway API v1 is stable. The wire protocol is unchanged from the v1-d2 baseline used by both 1.0.0 releases.

- [Gateway API v1 contract](https://github.com/c1emon/external-nat-controller/blob/f993a8e04e46499668cffcdb8cef836fcb0897e0/docs/gateway-api.md)
- Target pairing for validation: [OPNsense plugin 1.0.0](https://github.com/c1emon/opnsense-external-nat/releases/tag/v1.0.0), existing `os-external-nat-1.0.0.pkg` (SHA-256 `173daf946069875a358e38a9202a0eb529e909ab739b70d9520675273a7e3bb8`). No new plugin package is required.
- Tested Kubernetes, OPNsense, deployment modes and architectures — Pending M5A
- Verified scenarios, evidence, known limitations and recovery notes — Pending M5A

## Installation and upgrades

Verify the attached files against the approved `SHA256SUMS`. Use the matching Helm chart or Kubernetes manifests. For an external Linux VM, use the controller archive and its systemd configuration. The `kubectl ext-nat` plugin is available for Linux and macOS. Both tools ship for amd64 and arm64.

For a new installation, install the gateway plugin separately. Keep an existing 1.0.0 plugin in place. The controller rejects a ServiceAccount named `default`. If an existing VM uses that identity, complete the identity handoff with the old controller before upgrading. Choose endpoint protection before enabling mappings. Independent mode requires the operator to prevent early VIP reuse. Cooperative mode requires the LB Claim CRD, policy and permissions.

For an existing installation, preserve gateway credentials, policy snapshots and mapping records. The three NAT CRDs are unchanged from 1.0.0. Verify the installed definitions before upgrading. If verification fails, keep the cleanup path available and check pending operations before any rollback.
