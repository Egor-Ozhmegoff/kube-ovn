#!/usr/bin/env bash
set -euo pipefail
export OVN_NB_DB=tcp:127.0.0.1:6641

if [[ ${1:-} == sync ]]; then
  ovn-nbctl --timeout=60 --wait=hv sync
  exit
fi

for tenant in 220 230; do
  second=0
  vm_cidr=172.16.133.1/28
  [[ $tenant == 230 ]] && second=1 && vm_cidr=172.16.136.1/24
  ovn-nbctl lr-add "tenant$tenant"
  for kind in pods vm; do
    cidr="172.16.$second.1/24"
    [[ $kind == vm ]] && cidr=$vm_cidr
    mac=$(printf '02:aa:00:%02x:00:01' "$tenant")
    ovn-nbctl -- ls-add "$kind$tenant" \
      -- lrp-add "tenant$tenant" "lr-$kind$tenant" "$mac" "$cidr" \
      -- lsp-add "$kind$tenant" "$kind$tenant-lr" \
      -- lsp-set-type "$kind$tenant-lr" router \
      -- lsp-set-addresses "$kind$tenant-lr" router \
      -- lsp-set-options "$kind$tenant-lr" "router-port=lr-$kind$tenant"
    ip="172.16.$second.11"
    suffix=01
    if [[ $kind == vm ]]; then
      ip="${vm_cidr%.1/*}.2"
      suffix=02
    fi
    mac=$(printf '02:00:%02x:01:00:%s' "$tenant" "$suffix")
    ovn-nbctl -- lsp-add "$kind$tenant" "$kind$tenant-vif" \
      -- lsp-set-addresses "$kind$tenant-vif" "$mac $ip"
  done
done
