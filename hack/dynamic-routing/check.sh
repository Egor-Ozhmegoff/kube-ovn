#!/usr/bin/env bash
set -euo pipefail
prefix=${1:?lab name}
sb() { docker exec "$prefix-central" ovn-sbctl --db=tcp:127.0.0.1:6642 --bare --no-headings "$@"; }
gw() { docker exec "$prefix-hv1" "$@"; }
hv() { docker exec "$prefix-hv2" "$@"; }
peer() { docker exec "$prefix-peer" "$@"; }
retry() {
  for i in {1..30}; do
    if "$@"; then return 0; fi
    sleep 1
  done
  echo "Timed out waiting for $*" >&2
  sb list Learned_Route >&2
  return 1
}
# Match both the logical router datapath and the output port.
learned() {
  local t=$1 cidr=$2 want=$3 port dp found
  port=$(sb --columns=_uuid find Port_Binding logical_port="tenant$t-evx-transit-tenant$t-hv1")
  [[ -n $port ]] || return 1
  dp=$(sb get Port_Binding "$port" datapath)
  found=$(sb --columns=nexthop find Learned_Route "logical_port=$port" "datapath=$dp" "ip_prefix=\"$cidr\"")
  [[ $found == "$want" ]]
}
next=10.213.191.100
for host in gw hv; do
  [[ $($host ovs-vsctl get Open_vSwitch . external_ids:ovn-encap-type) == geneve ]]
done
[[ -z $(hv ovs-vsctl --bare --columns=name find Interface type=vxlan) ]]
gateway_tunnel() {
  gw ovs-vsctl --columns=name,options find Interface type=vxlan | grep -F 'remote_ip=flow'
}
retry gateway_tunnel
[[ -z $(hv ip -o link show type vxlan) ]]
[[ -z $(hv ip -o link show type vrf) ]]
worker_pid=$(docker inspect -f '{{.State.Pid}}' "$prefix-hv2")
pid=$(docker inspect -f '{{.State.Pid}}' "$prefix-peer")
probe() {
  local ns=$1 dst=$2 src=$3 dev=$4 capture tunnel
  timeout 12 nsenter -t "$pid" -n tcpdump -lnni "$dev" -c 1 "icmp and src $src and dst $dst" &
  capture=$!
  if [[ $ns == vm* ]]; then
    sleep 1
    gw ip netns exec "$ns" ping -c 3 "$dst"
    wait "$capture"
    return
  fi
  timeout 5 nsenter -t "$worker_pid" -n tcpdump -lnni eth0 "udp dst port 6081 and dst host 10.213.192.11" > "$ns.geneve" 2>&1 &
  tunnel=$!
  sleep 1
  hv ip netns exec "$ns" ping -c 3 "$dst"
  wait "$capture"
  wait "$tunnel" || [[ $? == 124 ]]
  cat "$ns.geneve"
  grep -Fi 'Geneve' "$ns.geneve" >/dev/null
  grep -F "$src > $dst: ICMP echo request" "$ns.geneve" >/dev/null
}
advertised() {
  docker exec "$prefix-frr-peer" vtysh -c 'show bgp l2vpn evpn route' | grep -F "[2]:[0]:[48]:[$1]:[32]:[$2] RD 10.213.191.11:"
}
# Verify both MAC+IP advertisements before the VMs send any IPv4 traffic.
retry advertised 02:00:dc:01:00:02 172.16.133.2
retry advertised 02:00:e6:01:00:02 172.16.136.2
nsenter -t "$pid" -n ping -I br504221 -c 3 172.16.133.2
nsenter -t "$pid" -n ping -I br504231 -c 3 172.16.136.2
for t in 220 230; do
  other=$((450-t))
  retry learned "$t" "172.20.$t.0/24" "$next"
  retry learned "$t" 192.0.2.0/24 "$next"
  learned "$t" "172.20.$other.0/24" ""
  gw ip route show table "$t" | grep -F "192.0.2.0/24" | grep -F "dev evb$t proto bgp"
  peer ip -o link show master "vrf$t" | grep -F "br$t:"
  if [[ $t == 220 ]]; then
    probe pods220 192.0.2.10 172.16.0.11 vx220
    probe vm220 172.16.133.10 172.16.133.2 vx504221
  else
    probe pods230 192.0.2.10 172.16.1.11 vx230
    probe vm230 172.16.136.200 172.16.136.2 vx504231
  fi
  hv ip netns exec "pods$t" ping -c 2 "172.20.$t.10"
  if hv ip netns exec "pods$t" ping -c 1 "172.20.$other.10"; then
    echo "Unexpected cross-VRF connectivity from $t to $other" >&2
    exit 1
  fi
done
routes=$(docker exec "$prefix-frr-hv1" vtysh -c 'show bgp l2vpn evpn summary' -c 'show bgp l2vpn evpn route')
echo "$routes"
for ip in 172.16.133.10 172.16.136.200; do
  grep -F '[2]:' <<< "$routes" | grep -F ":[32]:[$ip] RD $next:"
done
for t in 220 230; do
  grep -F "[5]:[0]:[24]:[192.0.2.0] RD $next:$t" <<< "$routes"
done
sb list Learned_Route
peer ip addr del 192.0.2.10/24 dev host220
retry learned 220 192.0.2.0/24 ""
learned 230 192.0.2.0/24 "$next"
hv ip netns exec pods230 ping -c 2 192.0.2.10
peer ip addr add 192.0.2.10/24 dev host220
retry learned 220 192.0.2.0/24 "$next"
hv ip netns exec pods220 ping -c 2 192.0.2.10
withdrawn() {
  local routes
  routes=$(docker exec "$prefix-frr-peer" vtysh -c 'show bgp l2vpn evpn route') || return 1
  [[ $routes != *'[48]:[02:00:dc:01:00:02]'* && $routes == *'[48]:[02:00:e6:01:00:02]:[32]:[172.16.136.2]'* ]]
}
docker exec "$prefix-central" ovn-nbctl --db=tcp:127.0.0.1:6641 --timeout=30 --wait=hv lsp-del vm220-vif
retry withdrawn
echo "PASS: Native OVN EVPN L2/L3, VRF isolation, withdrawal and recovery"
