#!/usr/bin/env bash
# Run only on a disposable Linux Docker host with kernel VRF, VXLAN and OVS.
set -euo pipefail
cd "$(dirname "$0")"
: "${EXTERNAL_VXLAN_IMAGE:?Set to a Kube-OVN image containing OVN, OVS, iproute2 and ping}"
: "${CONTROLLER_TEST:?Set to the absolute path of the Linux controller.test binary}"
: "${DAEMON_TEST:?Set to the absolute path of the Linux daemon.test binary}"
work=$(mktemp -d)
prefix="ko-dr-$$"
cleanup() {
  for name in frr-hv1 frr-peer peer hv2 hv1 central; do
    if [[ $(docker inspect -f '{{index .Config.Labels "ko-dr"}}' "$prefix-$name" 2>/dev/null) == "$work" ]]; then
      docker rm -f "$prefix-$name"
    fi
  done
  for net in 191 192; do
    if [[ $(docker network inspect -f '{{index .Labels "ko-dr"}}' "$prefix-$net" 2>/dev/null) == "$work" ]]; then
      docker network rm "$prefix-$net"
    fi
  done
  rm -rf -- "$work"
}
trap cleanup EXIT
image=$EXTERNAL_VXLAN_IMAGE
for net in 191 192; do docker network create --label "ko-dr=$work" --subnet 10.213.$net.0/24 --opt com.docker.network.driver.mtu=9216 $prefix-$net; done
docker run -d --label "ko-dr=$work" --name $prefix-central --network $prefix-192 --ip 10.213.192.2 -v "$PWD:/lab:ro" -v "$CONTROLLER_TEST:/controller.test:ro" --entrypoint bash "$image" /lab/boot.sh central
for host in hv1 peer; do
 ip=11; if [ "$host" = peer ]; then ip=100; fi
 docker run -d --label "ko-dr=$work" --name $prefix-$host --privileged --network $prefix-191 --ip 10.213.191.$ip -v "$PWD:/lab:ro" --entrypoint sleep "$image" infinity
done
docker network connect --ip 10.213.192.11 $prefix-192 $prefix-hv1
docker run -d --label "ko-dr=$work" --name "$prefix-hv2" --privileged --network "$prefix-192" --ip 10.213.192.12 -v "$PWD:/lab:ro" --entrypoint sleep "$image" infinity
for index in 1 2; do
  docker exec "$prefix-hv$index" bash /lab/boot.sh worker "$index"
done
for i in {1..30}; do
  if docker exec "$prefix-central" ovn-nbctl --db=tcp:127.0.0.1:6641 show >/dev/null 2>&1; then break; fi
  sleep 1
done
docker exec "$prefix-central" bash /lab/topology.sh
docker exec "$prefix-hv2" bash /lab/endpoints.sh pods
docker exec "$prefix-hv1" bash /lab/endpoints.sh vm
docker exec "$prefix-hv1" bash /lab/frr-host.sh
docker cp "$DAEMON_TEST" "$prefix-hv1:/daemon.test"
docker exec -e KUBE_OVN_EVPN_LAB=yes "$prefix-hv1" /daemon.test -test.run '^TestExternalVXLANLinuxHost$' -test.v
docker exec $prefix-peer bash -ec '
sysctl -qw net.ipv4.ip_forward=1
for t in 220 230; do
 ip link add vrf$t type vrf table $t
 ip link set vrf$t up
 ip link add host$t type dummy
 ip link set host$t master vrf$t up
 ip addr add 172.20.$t.10/24 dev host$t
 ip addr add 192.0.2.10/24 dev host$t
 l2=504221; addr=172.16.133.10/28
 if [ $t = 230 ]; then l2=504231; addr=172.16.136.200/24; fi
 for v in $t $l2; do
  ip link add br$v type bridge
  ip link add vx$v type vxlan id $v local 10.213.191.100 dstport 4789 nolearning
  ip link set vx$v master br$v up
  ip link set br$v master vrf$t address 02:ff:00:00:00:01 up
 done
 ip addr add $addr dev br$l2
done'
cd "$work"
for host in hv1 peer; do
 ip=10.213.191.11; neighbor=10.213.191.100; proto="kernel route-map EXPORT-OVN"
 if [ "$host" = peer ]; then ip=10.213.191.100; neighbor=10.213.191.11; proto=connected; fi
 mkdir -p "$host"
 {
 for t in 220 230; do printf 'vrf vrf%s\n vni %s\nexit-vrf\n' "$t" "$t"; done
 cat <<EOF
ip prefix-list OVN permit 172.16.0.0/16 le 32
route-map EXPORT-OVN permit 10
 match ip address prefix-list OVN
exit
router bgp 65000
 bgp router-id $ip
 no bgp default ipv4-unicast
 neighbor $neighbor remote-as 65000
 address-family l2vpn evpn
  neighbor $neighbor activate
  advertise-all-vni
  advertise-svi-ip
 exit-address-family
exit
EOF
 for t in 220 230; do
 cat <<EOF
router bgp 65000 vrf vrf$t
 bgp router-id $ip
 no bgp default ipv4-unicast
 address-family ipv4 unicast
  redistribute $proto
 exit-address-family
 address-family l2vpn evpn
  rd $ip:$t
  route-target import 65000:$t
  route-target export 65000:$t
  advertise ipv4 unicast
 exit-address-family
exit
EOF
 done
 } > "$host/frr.conf"
 touch "$host/vtysh.conf"
 docker run -d --label "ko-dr=$work" --privileged --name $prefix-frr-$host --network container:$prefix-$host -v "$PWD/$host:/etc/frr" --entrypoint sh "${FRR_IMAGE:-quay.io/frrouting/frr:10.7.1}" -ec '/usr/lib/frr/mgmtd -d; /usr/lib/frr/zebra -d -f /dev/null; /usr/lib/frr/bgpd -d -f /dev/null; vtysh -b; exec sleep infinity'
done
docker exec -e KUBE_OVN_EVPN_LAB=yes "$prefix-central" /controller.test -test.run '^TestExternalVXLANLinuxPeer$' -test.v
docker exec "$prefix-central" bash /lab/topology.sh sync
docker exec "$prefix-central" ovn-nbctl --db=tcp:127.0.0.1:6641 show
bash "$OLDPWD/check.sh" "$prefix"
