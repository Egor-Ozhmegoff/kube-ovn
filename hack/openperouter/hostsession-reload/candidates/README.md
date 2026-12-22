# Configuration candidates, 2026-11-26

All files here are **failed experiments**, not deployment configuration.
Kube-OVN still rejects native hostSession. The source contract is OpenPERouter
`60a1285935b10eb0b1cf07e4533faefedde3d4d3`, FRR 10.6.0. Runtime code and native
OpenPERouter ownership were not changed to make these experiments pass.

The original candidate A remains in `../raw.conf`, `../before.conf` and
`../after.conf`, with its historical negative evidence. It was not rerun
unchanged as a proposed fix. Whitespace normalization does not change its FRR
commands or their order.

| Candidate | Change from A | Observed failure |
| --- | --- | --- |
| B, `b-af.conf` | Cancel activate, inbound/outbound route-map for both neighbors in both AFs before deleting peers | Router-context deletion still precedes AF commands in reloader output; positive and negative AF commands fail |
| C, `c-exact.conf` | B with full `no neighbor … remote-as 64515` | Same ordering failure |
| D, `d-asdot-af.conf` | B in equivalent `router bgp 0.64514` context | AF cancellations in the alias context run after peer deletion and fail |
| E, `e-router-reset.conf` | Delete tenant BGP and rebuild using ASDOT | Some calls return zero while local neighbors and attachment network/RIB entries remain; later calls can also fail |
| F, `f-asdot.conf` | A in ASDOT context without explicit AF-neighbor cancellations | Empty/cold repeated reload can pass; transition from original configuration fails when the second reloader pass repeats `no network` on an absent entry |
| G, `g-af-reset.conf` | Reset both unicast AFs before rebuilding redistribution | `no address-family ipv4/ipv6 unicast` is rejected by this FRR CLI |
| H, `h-asdot-pairs.conf` | F with `network` immediately before each `no network` | Reload codes can all be zero, but attachment /32 appears in early and post-reload BGP RIB snapshots |

These results do not prove that every conceivable configuration is impossible.
They establish that none of the tested mechanisms satisfies the required
contract. In particular, passing CLI application or a late running-config
snapshot does not establish absence of temporary attachment announcements.

## Why AF cancellation alone does not work

The FRR 10.6.0 `frr-reload.py` functions `Config.load_contexts/save_contexts`
and `Context.add_lines` combine repeated router/AF contexts. They retain both
positive commands from the original renderer and appended negative commands;
they do not evaluate their final effective state. `compare_context_objects`
then computes differences, and the reload path applies two passes, appending
first-pass additions again on the second pass.

Thus textual order in RawFRRConfig is not the execution order of the reload.
B's router-context `no neighbor` is emitted before the AF contexts, including
the positive `activate`/route-map commands that still require that neighbor.
F's distinct ASDOT context delays deletion, but the second pass can remove
the same network twice. H avoids that CLI error by recreating the network;
the observed transient RIB entry violates the experiment's acceptance gate.

The pinned OpenPERouter `internal/frrconfig/frrconfig.go:Update` propagates
nonzero reload status. Ignoring that status or keeping a shutdown/Idle peer
was not used as a workaround. No GoBGP runtime or unmanaged production veth
was introduced.

## Reproduce a candidate

Run the original renderer twice into fresh directories. Use `debug` for G/H
to include the original renderer's BGP neighbor/update diagnostics; other
reported candidates used `informational`.

```sh
bash hack/openperouter/hostsession-reload/generate.sh /path/to/openperouter /tmp/h-first hack/openperouter/hostsession-reload/candidates/h-asdot-pairs.conf debug
bash hack/openperouter/hostsession-reload/generate.sh /path/to/openperouter /tmp/h-second hack/openperouter/hostsession-reload/candidates/h-asdot-pairs.conf debug
diff -u /tmp/h-first/before.conf /tmp/h-second/before.conf
diff -u /tmp/h-first/after.conf /tmp/h-second/after.conf
bash hack/openperouter/hostsession-reload/run.sh /tmp/h-results /tmp/h-first
```

`cold` loads the candidate with `vtysh -b`, `reload` first loads the old positive
configuration, and `empty` starts with an empty BGP configuration and applies
the candidate through the normal `--test` then `--reload` path. Each successful
collector runs three reload pairs and restarts FRR with the generated file.
A CLI failure during boot stops that collector; it is not recorded as a
successful reload or restart. `check.py RESULTS cold reload empty` requires
complete results for all requested modes. The run returns nonzero for failed
reload codes or unwanted neighbors/networks/RIB entries.

The generator uses original IPAM and FRR rendering, with L3VNIConfig inputs
matching the audited conversion. It does not execute the full native
controller. The normalized output retains every FRR command in order.

## Observation limits

Optional TCP observation is enabled with a third `true` argument to `run.sh`.
It uses a veth and observer namespace **only inside the disposable container**,
with addresses of both generated local peers. This is a measuring fixture,
not a native OpenPERouter attachment lifecycle test. The observer records
TCP/179 packets on that link with phase/time. The old configuration in `reload`
must produce SYNs for both families as a positive control; otherwise the checker
fails instead of claiming absence of candidate connection attempts.

Early RIB snapshots are taken before the observer's post-load wait. Debug logs
also show creation/deletion of peer objects, which is distinct from a TCP
connection attempt. A bounded capture with no SYN is not a guarantee over all
scheduling, scale, or failure conditions. The observer only decodes direct
IPv4/IPv6 TCP without extension headers; these fixtures use that format.

There is no established external EVPN peer in this reproducer. Retaining its
configuration is not a test of external reachability, UPDATE delivery,
redistribution/withdrawal, or a proof that no temporary UPDATE reached a fabric.
Those checks and native veth lifecycle remain unconfirmed because no candidate
has passed the preceding compatibility gate. Cisco/KubeVirt E2E is not covered.

## Static configuration ownership

The existing API supports both Kubernetes RawFRRConfig and local bootstrap:
`api/static/config.go:PERouterConfig.RawFRRConfigs` has the `rawfrrconfigs` key,
and `static_configuration_reader.go` converts those specs to native objects.
For a node-local experiment, the shape is:

```yaml
# FAILED CANDIDATE INPUT SHAPE ONLY; not a deployable configuration.
rawfrrconfigs:
  - priority: 100
    rawConfig: |
      # Insert exactly one candidate's payload for this node index here.
```

This existing mechanism does not make the tested payload compatible. The
external configuration owner must provide a verified payload and per-node
addresses. Kube-OVN neither writes FRR configuration nor certifies effective
BGP behavior by reading hostSession YAML. A new attachment-only API is not
asserted to be the only possible solution.
