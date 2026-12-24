#!/usr/bin/env bash
set -euo pipefail

endpoint() {
  local name=$1 ip=$2 gateway=$3 mac=$4
  ip netns add "$name"
  ip link add "$name" type veth peer name eth0 netns "$name"
  ip link set "$name" mtu 9000 up
  ip -n "$name" link set lo up
  ip -n "$name" link set eth0 address "$mac" mtu 9000 up
  ip -n "$name" addr add "$ip" dev eth0
  ip -n "$name" route add default via "$gateway"
  ovs-vsctl add-port br-int "$name" -- set Interface "$name" "external_ids:iface-id=$name-vif"
}

case ${1:?pods or vm} in
  pods)
    endpoint pods220 172.16.0.11/24 172.16.0.1 02:00:dc:01:00:01
    endpoint pods230 172.16.1.11/24 172.16.1.1 02:00:e6:01:00:01
    ;;
  vm)
    endpoint vm220 172.16.133.2/28 172.16.133.1 02:00:dc:01:00:02
    endpoint vm230 172.16.136.2/24 172.16.136.1 02:00:e6:01:00:02
    ;;
  *) exit 2 ;;
esac
