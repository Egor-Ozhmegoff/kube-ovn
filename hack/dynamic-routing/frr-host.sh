#!/usr/bin/env bash
set -euo pipefail
# Control-plane devices for FRR and ovn-controller in the disposable gateway.
for t in 220 230; do
  ip link add vrf$t type vrf table $t
  ip link set vrf$t up
  l2=504221
  [[ $t == 220 ]] || l2=504231
  for v in $t $l2; do
    ip link add evb$v type bridge
    ip link add evx$v type vxlan id $v local 10.213.191.11 dstport 60000 nolearning
    ip link add eva$v type dummy
    for iface in evb$v evx$v eva$v; do
      sysctl -qw "net.ipv6.conf.$iface.disable_ipv6=1"
    done
    ip link set evx$v master evb$v up
    ip link set eva$v master evb$v up
    ip link set evb$v master vrf$t address 02:ee:0b:00:00:00 up
  done
done
ovs-vsctl set Open_vSwitch . external_ids:ovn-evpn-local-ip=10.213.191.11 \
  external_ids:ovn-evpn-vxlan-ports=4789 \
  external_ids:dynamic-routing-port-mapping=lr-transit220=evb220,lr-transit230=evb230
