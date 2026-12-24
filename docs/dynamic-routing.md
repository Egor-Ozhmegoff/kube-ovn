# OVN dynamic routing with external FRR

Enable native IPv4 EVPN per custom VPC. The default configuration leaves it
disabled. A VPC selects an L3 VNI and a host VRF. A routed overlay Subnet can
also select an L2 VNI for bridged traffic. Ordinary subnets in the VPC can
use the learned IP routes without extending their L2 domain.

FRR runs in the same Linux network namespace as ovn-controller on the gateway.
It peers with the remote FRR over BGP L2VPN EVPN. Zebra installs remote route
type 5 prefixes in the corresponding Linux table and remote MAC/IP and VTEP
information in neighbors and FDBs. OVN learns through Netlink, records routes
in SB Learned_Route and programs forwarding. The controller configures NB
only. See [OVN dynamic routing](https://docs.ovn.org/en/latest/topics/dynamic-routing/architecture.html).

## Before enabling

- Upgrade CRDs, RBAC, controller, daemon, webhook and the OVS/OVN image together.
  Use kernel OVS 3.7.1+ and OVN 26.03.3+ with CAP_NET_ADMIN for ovn-controller.
  This integration excludes IPsec, the default VPC, VPC peering and enableExternal.
- Use Geneve on every OVN chassis. Only FRR chassis need EVPN settings.
  Place VIFs of an L2-extended subnet on declared, validated FRR nodes
  using node affinity. CNI ADD rejects these VIFs on ordinary workers.
  A subnet without externalVXLAN can use learned IP routes from any worker.

## Native EVPN data path

On each participating FRR chassis, ovn-controller monitors the Linux bridge
FDB, VXLAN FDB and neighbor entries via Netlink. It discovers remote VTEPs
and MACs locally. It programs a flow-based VXLAN port on br-int and selects
the VNI and remote destination using OpenFlow. Fabric traffic uses UDP
4789. Geneve between OVN chassis continues to use UDP 6081.

The controller configures the VPC transit logical switch with the L3 VNI
and each extended subnet switch with its L2 VNI. Both receive
`dynamic-routing-vni`, the bridge, VXLAN and advertise interface names,
`dynamic-routing-fdb-prefer-local=true` and
`dynamic-routing-redistribute=fdb,ip`. OVN publishes local FDB and IP
bindings in Linux so FRR can originate EVPN type 2 before a VM sends
traffic. The logical router uses a dedicated VRF name and table ID.
Its gateway port maps to the L3 bridge for learning type 5 prefixes.
The transit address belongs to the OVN router port.

## Prepare each FRR chassis

The operator provisions a unique external VTEP address separate from the
Geneve address. For each VNI, create a dedicated Linux bridge in the
tenant VRF with exactly two ports, a VXLAN device with `nolearning` and
an advertise dummy. Bring all interfaces up. Set the L3 bridge MAC to the
annotated router MAC. Reserve a separate Linux control port (60000 in
the lab) so the kernel VXLAN device does not take OVS's UDP socket.
The remote Linux peer uses UDP 4789. See the [gateway setup](../hack/dynamic-routing/frr-host.sh).

Set the following OVS keys only on FRR nodes. Merge existing routing port
mappings when applying the example.

```sh
ovs-vsctl set Open_vSwitch . external_ids:ovn-evpn-local-ip=10.213.191.11 \
  external_ids:ovn-evpn-vxlan-ports=4789 \
  external_ids:dynamic-routing-port-mapping=lr-transit220=evb220,lr-transit230=evb230
kubectl annotate node hv1 ovn.kubernetes.io/external-vxlan-ip=10.213.191.11 \
  ovn.kubernetes.io/external-vxlan-router-mac=02:ee:0b:00:00:00
```

Configure matching route targets and distinct route distinguishers in FRR.
Enable advertise-all-vni and the L2VPN EVPN neighbor. Associate each VRF
with its L3 VNI and enable advertise ipv4 unicast. Filter kernel route
redistribution to the intended OVN prefixes per VRF. The lab permits
172.16.0.0/16 and its more specific prefixes on the gateway.

## Example

```yaml
apiVersion: kubeovn.io/v1
kind: Vpc
metadata:
  name: tenant220
spec:
  externalVXLAN:
    vni: 220
    gatewayNodes:
      - node: hv1
        transitCIDR: 169.254.220.11/24
        routingPort: lr-transit220
    frr:
      vrf: vrf220
      tableID: 220
      bridge: evb220
      vxlan: evx220
      advertise: eva220
      controlPort: 60000
---
apiVersion: kubeovn.io/v1
kind: Subnet
metadata:
  name: vm220
spec:
  vpc: tenant220
  cidrBlock: 172.16.133.0/28
  gateway: 172.16.133.1
  gatewayType: distributed
  natOutgoing: false
  externalVXLAN:
    vni: 504221
    gatewayMAC: "02:aa:00:dc:00:01"
    frr:
      vrf: vrf220
      tableID: 220
      bridge: evb504221
      vxlan: evx504221
      advertise: eva504221
      controlPort: 60000
```

Use a separate VRF name and table for each VPC. All L2 and L3 VNIs must be
unique. The table ID can differ from the VNI. Use `gatewayNodes` even
when the VPC has only one gateway. The daemon checks existing
host configuration and publishes the external-vxlan-validated annotation.
The controller selects the first ready, validated egress candidate for
the distributed gateway port. The VPC status field externalVXLANReadyNodes
identifies this selection. A node with `egress: false` is excluded from
egress selection. Native L2 learning is chassis-local. A failed host validation can
suspend all attachments on that gateway. Monitor BGP health separately.

**MAC mobility limitation.** Keep L2 workloads on the active gateway when
the fabric returns traffic through the L3 VNI. After a move, the peer can
learn the new VTEP through a type 2 route and send replies to that VTEP.
Only the selected gateway has a distributed gateway port for those replies.

To disable, remove externalVXLAN from subnets before removing it from the
VPC. Kube-OVN leaves host devices intact.

## Reproduce the two-VRF test

On a disposable Linux Docker host with VRF, VXLAN, kernel OVS, nsenter, iputils ping and
tcpdump, reserve 10.213.191.0/24 and 10.213.192.0/24. Build the controller
and daemon tests for the host architecture and supply a Kube-OVN image containing OVN,
OVS, bash, iproute2 and ping. The default FRR image is quay.io/frrouting/frr:10.7.1.

```sh
CGO_ENABLED=0 go test -c -o /tmp/controller.test ./pkg/controller
CGO_ENABLED=0 go test -c -o /tmp/daemon.test ./pkg/daemon
sudo env CONTROLLER_TEST=/tmp/controller.test DAEMON_TEST=/tmp/daemon.test \
  EXTERNAL_VXLAN_IMAGE="$IMAGE" \
  bash hack/dynamic-routing/lab.sh
```

The [lab](../hack/dynamic-routing/lab.sh) starts separate OVN and Linux
network namespaces with one FRR process group on each side. It uses synthetic
Kubernetes informers and a test acknowledgement, real NB/SB databases and
the controller reconciliation code. It does not deploy Kubernetes or run
kubelet CNI ADD/DEL. The lab runs daemon validation against real
Netlink and OVS state on hv1. L2 VMs run on hv1 and routed pods on the Geneve-only hv2. The peer runs Linux
and FRR without OVN. This setup does not exercise gateway failover.

| VRF | L3 VNI | L2 VNI | Linux L3 endpoint | Linux L2 endpoint |
| --- | --- | --- | --- | --- |
| vrf220 | 220 | 504221 | 172.20.220.10 | 172.16.133.10 |
| vrf230 | 230 | 504231 | 172.20.230.10 | 172.16.136.200 |

Both VRFs also advertise 192.0.2.0/24. The test checks the SB datapath and
port, verifies ICMP inside Geneve on the worker, captures ICMP on each
receiving VXLAN interface, tests cross-VRF denial,
then withdraws and restores the shared prefix in vrf220 while checking vrf230.
The lab removes its containers and networks on exit.
