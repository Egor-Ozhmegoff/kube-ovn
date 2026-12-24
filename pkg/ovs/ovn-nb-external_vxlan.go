package ovs

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/ovn-kubernetes/libovsdb/ovsdb"

	kubeovnv1 "github.com/kubeovn/kube-ovn/pkg/apis/kubeovn/v1"
	ovsclient "github.com/kubeovn/kube-ovn/pkg/ovsdb/client"
	"github.com/kubeovn/kube-ovn/pkg/ovsdb/ovnnb"
	"github.com/kubeovn/kube-ovn/pkg/util"
)

var externalVXLANOptions = []string{
	"dynamic-routing-vni", "dynamic-routing-bridge-ifname", "dynamic-routing-vxlan-ifname",
	"dynamic-routing-advertise-ifname", "dynamic-routing-fdb-prefer-local",
	"dynamic-routing-redistribute",
}

// ReconcileExternalVXLANSwitch manages only this feature's LS options. The
// cluster tunnel key and unrelated switch configuration are never changed.
func (c *OVNNbClient) ReconcileExternalVXLANSwitch(lsName string, config *kubeovnv1.ExternalVXLAN) error {
	ls, err := c.GetLogicalSwitch(lsName, config == nil)
	if err != nil || ls == nil {
		return err
	}
	owned := ls.ExternalIDs[util.ExternalVXLANOwner] == lsName
	if config == nil && !owned {
		return nil
	}
	if config != nil && !owned && ls.OtherConfig["dynamic-routing-vni"] != "" {
		return fmt.Errorf("logical switch %s already has externally managed EVPN configuration", lsName)
	}
	otherConfig, externalIDs := maps.Clone(ls.OtherConfig), maps.Clone(ls.ExternalIDs)
	if otherConfig == nil {
		otherConfig = map[string]string{}
	}
	if externalIDs == nil {
		externalIDs = map[string]string{}
	}
	for _, key := range externalVXLANOptions {
		delete(otherConfig, key)
	}
	delete(externalIDs, util.ExternalVXLANOwner)
	if config != nil {
		if config.FRR == nil {
			return fmt.Errorf("logical switch %s requires a host FRR interface contract", lsName)
		}
		bridge, vxlan, advertise := config.FRR.Bridge, config.FRR.VXLAN, config.FRR.Advertise
		otherConfig["dynamic-routing-redistribute"] = "fdb,ip"
		otherConfig["dynamic-routing-vni"] = strconv.FormatUint(uint64(config.VNI), 10)
		otherConfig["dynamic-routing-bridge-ifname"] = bridge
		otherConfig["dynamic-routing-vxlan-ifname"] = vxlan
		otherConfig["dynamic-routing-advertise-ifname"] = advertise
		otherConfig["dynamic-routing-fdb-prefer-local"] = "true"
		externalIDs[util.ExternalVXLANOwner] = lsName
	}
	if maps.Equal(ls.OtherConfig, otherConfig) && maps.Equal(ls.ExternalIDs, externalIDs) {
		return nil
	}
	ls.OtherConfig, ls.ExternalIDs = otherConfig, externalIDs
	ops, err := c.Where(ls).Update(ls, &ls.OtherConfig, &ls.ExternalIDs)
	if err != nil {
		return err
	}
	return c.Transact("external-vxlan-switch", ops)
}

// ExternalVXLANRouterGateway identifies the chassis hosting the EVPN DGP.
type ExternalVXLANRouterGateway struct {
	Node, MAC, Chassis, TransitCIDR string
	RoutingPort                     string
	Active                          bool
}

func (c *OVNNbClient) ReconcileExternalVXLANRouter(lrName string, gateway *ExternalVXLANRouterGateway, config *kubeovnv1.ExternalVXLANGateway) error {
	lsName := util.ExternalVXLANTransitSwitch(lrName)
	ls, err := c.GetLogicalSwitch(lsName, true)
	if err != nil {
		return err
	}
	if ls != nil && ls.ExternalIDs[util.ExternalVXLANOwner] != lsName {
		return fmt.Errorf("external VXLAN transit switch %s is not owned by Kube-OVN external VXLAN", lsName)
	}
	if config == nil || gateway == nil {
		if err := c.reconcileExternalVXLANRouting(lrName, nil); err != nil {
			return err
		}
		if err := c.cleanupExternalVXLANGateways(lrName, ""); err != nil {
			return err
		}
		if ls == nil {
			return nil
		}
		return c.DeleteLogicalSwitch(lsName)
	}
	if ls == nil {
		row := &ovnnb.LogicalSwitch{
			UUID: ovsclient.NamedUUID(), Name: lsName,
			ExternalIDs: map[string]string{"vendor": util.CniTypeName, util.ExternalVXLANOwner: lsName},
		}
		creation, err := c.Create(row)
		if err != nil {
			return err
		}
		ops := append([]ovsdb.Operation{ConstructWaitForNameNotExistsOperation(lsName, "Logical_Switch")}, creation...)
		created, err := c.TransactConditional("external-vxlan-transit-create", ops)
		if err != nil {
			return err
		}
		if !created {
			return fmt.Errorf("transit switch %s was created concurrently; retry reconciliation", lsName)
		}
	}
	if err := c.ReconcileExternalVXLANSwitch(lsName, &config.ExternalVXLAN); err != nil {
		return err
	}
	if err := c.cleanupExternalVXLANGateways(lrName, externalVXLANRouterPort(lrName, gateway.Node)); err != nil {
		return err
	}
	if err := c.reconcileExternalVXLANPort(lrName, *gateway); err != nil {
		return err
	}
	return c.reconcileExternalVXLANRouting(lrName, config)
}

func externalVXLANRouterPort(router, node string) string {
	return LogicalRouterPortName(router, util.ExternalVXLANTransitSwitch(router)) + "-" + node
}

func externalVXLANPeerPort(router, node string) string {
	return LogicalSwitchPortName(router, util.ExternalVXLANTransitSwitch(router)) + "-" + node
}

func (c *OVNNbClient) reconcileExternalVXLANPort(router string, gateway ExternalVXLANRouterGateway) error {
	lsName, port := util.ExternalVXLANTransitSwitch(router), externalVXLANRouterPort(router, gateway.Node)
	lr, err := c.GetLogicalRouter(router, false)
	if err != nil {
		return err
	}
	ls, err := c.GetLogicalSwitch(lsName, false)
	if err != nil {
		return err
	}
	lrp, err := c.GetLogicalRouterPort(port, true)
	if err != nil {
		return err
	}
	lsp, err := c.GetLogicalSwitchPort(externalVXLANPeerPort(router, gateway.Node), true)
	if err != nil {
		return err
	}
	var ops []ovsdb.Operation
	create := lrp == nil
	if lrp == nil {
		lrp = &ovnnb.LogicalRouterPort{UUID: ovsclient.NamedUUID(), Name: port}
	} else if !slices.Contains(lr.Ports, lrp.UUID) || (lrp.ExternalIDs[util.ExternalVXLANOwner] != lsName) {
		return fmt.Errorf("external VXLAN router port %s has a different owner", port)
	}
	lrp.MAC, lrp.Networks = strings.ToLower(gateway.MAC), []string{gateway.TransitCIDR}
	lrp.Options = maps.Clone(lrp.Options)
	if lrp.Options == nil {
		lrp.Options = map[string]string{}
	}
	lrp.Options["dynamic-routing-port-name"] = gateway.RoutingPort
	lrp.Options["dynamic-routing-maintain-vrf"] = "false"
	delete(lrp.Options, "dynamic-routing-no-learning")

	lrp.ExternalIDs = maps.Clone(lrp.ExternalIDs)
	if lrp.ExternalIDs == nil {
		lrp.ExternalIDs = map[string]string{}
	}
	lrp.ExternalIDs["vendor"], lrp.ExternalIDs[util.ExternalVXLANOwner] = util.CniTypeName, lsName
	lrp.ExternalIDs[util.ExternalVXLANNode] = gateway.Node
	if create {
		ops, err = c.CreateLogicalRouterPortOp(lrp, router)
	} else {
		ops, err = c.Where(lrp).Update(lrp, &lrp.MAC, &lrp.Networks, &lrp.ExternalIDs, &lrp.Options)
	}
	if err != nil {
		return err
	}
	if lsp == nil {
		lsp = &ovnnb.LogicalSwitchPort{UUID: ovsclient.NamedUUID(), Name: externalVXLANPeerPort(router, gateway.Node), Type: "router", Addresses: []string{"router"}, Options: map[string]string{"router-port": port}, ExternalIDs: map[string]string{"vendor": util.CniTypeName, util.ExternalVXLANOwner: lsName}}
		creation, err := c.CreateLogicalSwitchPortOp(lsp, lsName)
		if err != nil {
			return err
		}
		ops = append(ops, creation...)
	} else if !slices.Contains(ls.Ports, lsp.UUID) || lsp.ExternalIDs[util.ExternalVXLANOwner] != lsName || lsp.Type != "router" || lsp.Options["router-port"] != port {
		return fmt.Errorf("external VXLAN switch port %s has a different owner or type", lsp.Name)
	}
	if err := c.Transact("external-vxlan-port", ops); err != nil {
		return err
	}
	return c.ReconcileGatewayChassises(port, []string{gateway.Chassis})
}

func (c *OVNNbClient) reconcileExternalVXLANRouting(router string, config *kubeovnv1.ExternalVXLANGateway) error {
	lr, err := c.GetLogicalRouter(router, true)
	if err != nil || lr == nil {
		return err
	}
	const ownerKey = "kube-ovn-external-vxlan-routing"
	desired := util.ExternalVXLANRouterOptions(config)
	if lr.ExternalIDs[ownerKey] == "" && len(desired) == 0 {
		return nil
	}
	options, ids := maps.Clone(lr.Options), maps.Clone(lr.ExternalIDs)
	if options == nil {
		options = map[string]string{}
	}
	if ids == nil {
		ids = map[string]string{}
	}
	// Delete only the keys owned by this integration, not other route options.
	for _, key := range []string{"dynamic-routing", "dynamic-routing-vrf-name", "dynamic-routing-vrf-id", "dynamic-routing-redistribute"} {
		delete(options, key)
	}
	delete(ids, ownerKey)
	if len(desired) != 0 {
		maps.Copy(options, desired)
		ids[ownerKey] = router
	}
	if maps.Equal(options, lr.Options) && maps.Equal(ids, lr.ExternalIDs) {
		return nil
	}
	lr.Options, lr.ExternalIDs = options, ids
	ops, err := c.Where(lr).Update(lr, &lr.Options, &lr.ExternalIDs)
	if err != nil {
		return err
	}
	return c.Transact("external-vxlan-routing", ops)
}

// Cleanup removes only the former attachment's owned NB state. It never
// synthesizes routes or MAC bindings; remote state belongs to OVN/FRR.
func (c *OVNNbClient) cleanupExternalVXLANGateways(router, desired string) error {
	owner := util.ExternalVXLANTransitSwitch(router)
	ports, err := c.ListLogicalRouterPorts(nil, func(row *ovnnb.LogicalRouterPort) bool {
		return row.ExternalIDs[util.ExternalVXLANOwner] == owner
	})
	if err != nil {
		return err
	}
	for _, port := range ports {
		if desired == port.Name {
			continue
		}
		node := port.ExternalIDs[util.ExternalVXLANNode]
		if node == "" || port.Name != externalVXLANRouterPort(router, node) {
			return fmt.Errorf("unexpected EVPN router port %s for node %q", port.Name, node)
		}
		peer := externalVXLANPeerPort(router, node)
		lsp, err := c.GetLogicalSwitchPort(peer, true)
		if err != nil {
			return err
		}
		if lsp != nil && (lsp.ExternalIDs[util.ExternalVXLANOwner] != owner || lsp.Options["router-port"] != port.Name) {
			return fmt.Errorf("refusing to delete foreign switch port %s", peer)
		}
		if err := c.RemoveLogicalPatchPort(peer, port.Name); err != nil {
			return err
		}
	}
	return nil
}
