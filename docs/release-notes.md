External NAT Controller publishes Kubernetes LoadBalancer Services through a single OPNsense gateway. It supports IPv4 and IPv6 DNAT, direct IPv6 firewall access, and optional VIP reservations with incus-lb-controller v0.4.0.

## Compatibility and validation

Gateway API v1 is stable. The wire protocol is unchanged from the v1-d2 baseline used by both 1.0.0 releases.

- Shared Gateway API v1 contract commit, paired OPNsense plugin and package checksum — Pending M5A
- Tested Kubernetes, OPNsense, deployment modes and architectures — Pending M5A
- Verified scenarios, evidence, known limitations and recovery notes — Pending M5A

## Installation and upgrades

Verify the attached files against the approved `SHA256SUMS`. Use the matching Helm chart or Kubernetes manifests. For an external Linux VM, use the controller archive and its systemd configuration. The `kubectl ext-nat` plugin is available for Linux and macOS. Both tools ship for amd64 and arm64.

Install the gateway plugin separately. The controller rejects a ServiceAccount named `default`. If an existing VM uses that identity, complete the identity handoff with the old controller before upgrading. Choose endpoint protection before enabling mappings. Independent mode requires the operator to prevent early VIP reuse. Cooperative mode requires the LB Claim CRD, policy and permissions.

For an existing installation, preserve gateway credentials, policy snapshots and mapping records. Update the three NAT CRDs before upgrading the controller. If verification fails, keep the cleanup path available and check pending operations before any rollback.
