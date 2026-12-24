#!/usr/bin/env bash
set -euo pipefail

mkdir -p /run/ovn /run/openvswitch /etc/openvswitch /var/log/ovn /var/log/openvswitch
if [[ $1 == central ]]; then
  for db in nb sb; do
    ovsdb-tool create "/run/ovn/$db.db" "/usr/share/ovn/ovn-$db.ovsschema"
    port=6641
    [[ $db == sb ]] && port=6642
    ovsdb-server "/run/ovn/$db.db" --remote="ptcp:$port:0.0.0.0" \
      --remote="punix:/run/ovn/ovn${db}_db.sock" --pidfile="/run/ovn/$db.pid" \
      --unixctl="/run/ovn/$db.ctl" --detach --log-file="/var/log/ovn/$db.log"
  done
  ovn-northd --ovnnb-db=tcp:127.0.0.1:6641 --ovnsb-db=tcp:127.0.0.1:6642 \
    --detach --pidfile --log-file
  exec sleep infinity
fi

ovsdb-tool create /etc/openvswitch/conf.db /usr/share/openvswitch/vswitch.ovsschema
ovsdb-server /etc/openvswitch/conf.db --remote=punix:/run/openvswitch/db.sock \
  --detach --pidfile --log-file
ovs-vsctl --no-wait init
ovs-vswitchd --detach --pidfile --log-file
ovs-vsctl -- add-br br-int -- set Bridge br-int fail_mode=secure
ovs-vsctl --timeout=10 show
if ! ip link show br-int >/dev/null 2>&1; then
  echo 'Kernel OVS datapath unavailable: this lab requires Linux Open vSwitch support.' >&2
  exit 1
fi

if [[ $1 == worker ]]; then
  index=${2:?worker index}
  ovs-vsctl set Open_vSwitch . external_ids:system-id="hv$index" \
    external_ids:hostname="hv$index" external_ids:ovn-remote=tcp:10.213.192.2:6642 \
    external_ids:ovn-encap-type=geneve external_ids:ovn-encap-ip="10.213.192.1$index"
  ovn-controller --detach --pidfile --log-file
fi
ovn-controller --version
ovs-vswitchd --version
