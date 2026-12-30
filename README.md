# external-nat-controller

Expose an existing Kubernetes `LoadBalancer` Service through an OPNsense gateway. A `NATMapping` selects the Service and the ports to publish. For example, you can forward public TCP port 8443 to a web Service on port 443 and keep its metrics port private.

**Stable release** · [External NAT Controller 1.1.0](https://github.com/c1emon/external-nat-controller/releases/tag/v1.1.0) · [OPNsense plugin 1.0.0](https://github.com/c1emon/opnsense-external-nat/releases/tag/v1.0.0)

The controller and plugin communicate over [Gateway API v1](docs/gateway-api.md) (stable). Controller 1.1.0 keeps the wire protocol used by both 1.0.0 releases. The two projects release independently. Check the tested pairing in the release notes before upgrading. The [Kubernetes resources](docs/api.md) remain at `external-nat.clemon.icu/v1alpha1`.

## Why use it?

Several applications can share one public IPv4 address. Application owners manage their entries alongside their Services, while the cluster operator controls which namespaces, destination IPs and ports are allowed. The gateway administrator decides which addresses and firewall rules the device can use.

The controller supports TCP and UDP, IPv4 and IPv6 DNAT, and direct IPv6 firewall access. With a dynamic address group, the [OPNsense plugin](https://github.com/c1emon/opnsense-external-nat) follows eligible WAN addresses even when the controller is temporarily offline.

## How it works

```mermaid
flowchart TB
    mapping["NATMapping"] --> ctl["External NAT Controller"]
    svc["LoadBalancer Service<br/>VIP and ports"] --> ctl
    policy["NATGateway and cluster policy"] --> ctl
    ctl <-->|"Optional VIPReservationClaim"| lb["Incus LB Controller"]
    ctl -->|"Gateway API v1 over HTTPS"| plugin["OPNsense plugin"]
    plugin -->|"Observed entries"| ctl
    ctl --> status["Gateway and mapping status"]
    plugin -->|"Local policy and interface addresses"| pf["PF rules"]
```

The load balancer supplies the virtual IP (VIP). Before opening a port, the controller checks who may use the VIP, protocol and Service port. In cooperative mode, [incus-lb-controller](https://github.com/c1emon/incus-lb-controller) confirms the reservation. In independent mode, the operator must prevent reuse of that endpoint until cleanup is verified.

Application traffic flows through the gateway and load balancer. The controller stays off the data path.

```mermaid
flowchart LR
    client["External client"] -->|"TCP 8443"| wan["OPNsense WAN"]
    wan -->|"DNAT"| vip["Service VIP<br/>TCP 443"]
    vip --> backend["Web backend"]
```

## Quick start

> [!IMPORTANT]
> Controller 1.1.0 passed [targeted upgrade and failover checks](docs/m5a.md#controller-110) on single-node K3s with OPNsense 26.7 Nano amd64. Start in an isolated network with one gateway. The controller can change live firewall rules once access is enabled.

### 1. Prepare the environment

- Use a Kubernetes cluster that supports the supplied CRDs and CEL rules. The local test baseline is Kubernetes 1.37. Point `kubectl` at the intended cluster.
- Install OPNsense plugin 1.0.0 separately or keep your existing 1.0.0 installation. [Verify the gateway](docs/operations.md#接入验证), reserve its managed rule space and allow only the intended WAN address, protocol, port pair and VIP range. Give the controller a dedicated account with Gateway Read and Gateway Write.
- Choose [independent or cooperative protection](docs/operations.md#claim-访问与初始化) before installing. For cooperation, install the LB Claim CRD and admission policy and enable Claim access. The default policy authorizes no load balancer class.

### 2. Deploy the controller

Download the [release assets](https://github.com/c1emon/external-nat-controller/releases/tag/v1.1.0) for your deployment. Follow the [installation guide](docs/install.md) to verify the checksums, prepare [webhook TLS](docs/webhook-tls.md), initialize policy on a new installation and install the CRDs and controller. Choose one deployment per cluster.

| Deployment | Configuration | Default |
| --- | --- | --- |
| In the cluster | [Helm or rendered YAML](config/examples/cluster-values.yaml) | Two replicas behind a webhook Service |
| On a Linux VM | [Cluster resources](config/examples/vm-values.yaml) and [systemd service](deploy/vm/README.md) | One instance with a stable HTTPS webhook URL |

All instances use the same Kubernetes Lease. Set the managed gateway name to `edge` for this example. Install the [kubectl plugin](docs/operations.md#管理员操作入口), bind the [API credentials and CA](docs/gateway-adapter-design.md#凭据绑定与轮换), and configure the [policy](docs/api.md#策略-configmap) and [NATGateway](docs/api.md#应用如何申请公网入口) for your site.

Inspect the gateway first and check that the controller has assigned an identity to the address group. Only [confirm access](docs/operations.md#确认网关能力) after verifying the device identity, permissions and forwarding path.

```sh
kubectl ext-nat gateway describe edge
kubectl ext-nat gateway confirm-capabilities edge
```

### 3. Expose an application

This example assumes an existing HTTPS Service named `web` in `production`, with one IPv4 VIP and a TCP Service port of 443. Check these prerequisites before applying the mapping.

- The Service's `spec.loadBalancerClass` matches a reservation rule in the cluster policy.
- The `network-system` namespace exists and can reference Services in `production`.
- Gateway `edge` allows this namespace to forward TCP 8443 to the VIP on port 443. Its static `public-v4` group contains just the WAN address you intend to expose.

```sh
kubectl get namespace network-system
kubectl -n production get service web -o yaml
```

```sh
kubectl apply -f - <<'EOF_MAPPING'
apiVersion: external-nat.clemon.icu/v1alpha1
kind: NATMapping
metadata:
  name: web-public
  namespace: network-system
spec:
  gateway: edge
  serviceRef:
    namespace: production
    name: web
  mappings:
    - families: [IPv4]
      protocols: [TCP]
      externalIPGroupRefs:
        ipv4: public-v4
      externalPorts: 8443
      servicePorts: 443
EOF_MAPPING
```

### 4. Verify access

```sh
kubectl -n network-system wait --for=condition=Ready natmapping/web-public --timeout=2m
kubectl ext-nat mapping describe web-public -n network-system
```

Check that the result matches the current generation, WAN address and VIP. From outside the gateway, connect to the published address on TCP 8443 using the application's HTTPS hostname. Verify the backend response and confirm that unrelated ports remain private. If the wait expires, inspect the mapping and gateway before retrying.

## Changing or removing a mapping

Edit the port or address selection in the manifest and reapply it. To change the Service reference or gateway, create a new mapping. Each controller deployment manages one gateway.

To withdraw the example, remove it from GitOps or run the following command for a manually managed mapping.

```sh
kubectl -n network-system delete natmapping web-public
```

Verify that new connections to the old entry stop reaching the backend. Existing sessions follow firewall state. If deletion stalls, [check cleanup evidence](docs/lifecycle.md#清理完成判据) before reusing the VIP. Keep the finalizer and gateway credentials in place while cleanup is pending.

## Upgrading from 1.0.0

Controller 1.1.0 adds [Helm scheduling and ServiceAccount options](docs/install.md#集群内调度与身份) and the read-only [`kubectl ext-nat claim status` command](docs/operations.md#协作退出诊断). The three NAT CRDs are unchanged.

If a VM uses a ServiceAccount named `default`, [complete the identity handoff](docs/install.md#升级和重装) before upgrading. Keep the existing ServiceAccount and its permissions while any Claim or cleanup responsibility remains. Setting `serviceAccount.create=false` can cause Helm to delete an account it previously managed.

## Development

Use Go 1.27.5 and Helm. Run these commands from the repository root.

```sh
make build cli
make test
make integration
```

Integration tests use isolated envtest binaries. For Claim tests, check out incus-lb-controller v0.4.0 alongside this repository or set `LB_CLAIMS_DIR` to its `config/claims` directory with `config/examples` beside it. See [local testing](docs/acceptance.md) for prerequisites and cross-repository tests.

## Further reading

The detailed guides are in Chinese. For local links between projects, check out both repositories side by side.

- [Kubernetes resources and policy](docs/api.md) · [Public address groups](docs/external-addresses.md) · [VIP reservations](docs/claim-design.md)
- [Operations and recovery](docs/operations.md) · [Monitoring](docs/monitoring.md) · [Mapping lifecycle](docs/lifecycle.md)
- [Gateway API v1 (Stable)](docs/gateway-api.md) · [Release guide](docs/release.md) · [Roadmap and validation](ROADMAP.md)
