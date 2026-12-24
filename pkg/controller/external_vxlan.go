package controller

import (
	"fmt"
	"net/netip"
	"strings"

	corev1 "k8s.io/api/core/v1"

	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/klog/v2"

	kubeovnv1 "github.com/kubeovn/kube-ovn/pkg/apis/kubeovn/v1"
	"github.com/kubeovn/kube-ovn/pkg/ovs"
	"github.com/kubeovn/kube-ovn/pkg/ovsdb/ovnnb"
	"github.com/kubeovn/kube-ovn/pkg/util"
)

func (c *Controller) validateExternalVXLANVNI(vni uint32, subnetName, vpcName string) error {
	subnets, err := c.subnetsLister.List(labels.Everything())
	if err != nil {
		return err
	}
	for _, subnet := range subnets {
		if subnet.Name != subnetName && subnet.Spec.ExternalVXLAN != nil && subnet.Spec.ExternalVXLAN.VNI == vni {
			return fmt.Errorf("external VXLAN VNI %d is already used by Subnet %s", vni, subnet.Name)
		}
	}
	vpcs, err := c.vpcsLister.List(labels.Everything())
	if err != nil {
		return err
	}
	for _, vpc := range vpcs {
		if vpc.Name != vpcName && vpc.Spec.ExternalVXLAN != nil && vpc.Spec.ExternalVXLAN.VNI == vni {
			return fmt.Errorf("external VXLAN VNI %d is already used by Vpc %s", vni, vpc.Name)
		}
	}
	return nil
}

// Validate isolation before createVpcRouter writes the VRF table into NB.
func (c *Controller) validateExternalVXLANVpc(vpc *kubeovnv1.Vpc) error {
	config := vpc.Spec.ExternalVXLAN
	if config == nil {
		return nil
	}
	if err := util.ValidateVpc(vpc); err != nil {
		return err
	}
	if err := c.validateExternalVXLANVNI(config.VNI, "", vpc.Name); err != nil {
		return err
	}
	if err := c.validateExternalVXLANFRRIsolation(vpc); err != nil {
		return err
	}
	return nil
}

// Select the DGP for IP route exchange. L2 advertisements are chassis-local.
func (c *Controller) selectExternalVXLANGateway(vpc *kubeovnv1.Vpc) (*ovs.ExternalVXLANRouterGateway, error) {
	if vpc.Spec.ExternalVXLAN == nil {
		return nil, nil
	}
	subnetObjects, err := c.subnetsLister.List(labels.Everything())
	if err != nil {
		return nil, err
	}
	vpcObjects, err := c.vpcsLister.List(labels.Everything())
	if err != nil {
		return nil, err
	}
	subnets := make([]kubeovnv1.Subnet, 0, len(subnetObjects))
	for _, subnet := range subnetObjects {
		subnets = append(subnets, *subnet)
	}
	vpcs := make([]kubeovnv1.Vpc, 0, len(vpcObjects))
	for _, object := range vpcObjects {
		vpcs = append(vpcs, *object)
	}
	for _, spec := range vpc.Spec.ExternalVXLAN.GatewayNodes {
		node, err := c.nodesLister.Get(spec.Node)
		if k8serrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		gateway, err := c.externalVXLANNodeGateway(spec, node)
		if err != nil {
			klog.ErrorS(err, "Invalid EVPN gateway", "node", node.Name)
			continue
		}
		if !gateway.Active {
			continue
		}
		if err := util.ValidateExternalVXLANHostContract(node, subnets, vpcs); err != nil {
			klog.ErrorS(err, "EVPN gateway is not validated", "node", node.Name)
			continue
		}
		chassis, err := c.OVNSbClient.GetChassisByHost(node.Name)
		if err != nil {
			klog.ErrorS(err, "EVPN gateway chassis unavailable", "node", node.Name)
			continue
		}
		gateway.Chassis = chassis.Name
		return &gateway, nil
	}
	return nil, nil
}

func (c *Controller) reconcileExternalVXLANVpc(vpc *kubeovnv1.Vpc, gateway *ovs.ExternalVXLANRouterGateway) error {
	if vpc.Spec.ExternalVXLAN == nil && !vpc.Status.ExternalVXLAN {
		return nil
	}
	if err := c.OVNNbClient.ReconcileExternalVXLANRouter(vpc.Name, gateway, vpc.Spec.ExternalVXLAN); err != nil {
		return err
	}
	vpc.Status.ExternalVXLANReadyNodes = nil
	if gateway != nil {
		vpc.Status.ExternalVXLANReadyNodes = []string{gateway.Node}
	}
	return nil
}

func (c *Controller) validateExternalVXLANFRRIsolation(vpc *kubeovnv1.Vpc) error {
	if vpc.Spec.ExternalVXLAN.FRR == nil {
		return nil
	}
	vpcs, err := c.vpcsLister.List(labels.Everything())
	if err != nil {
		return err
	}
	want := vpc.Spec.ExternalVXLAN.FRR
	for _, other := range vpcs {
		if other.Name == vpc.Name || other.Spec.ExternalVXLAN == nil || other.Spec.ExternalVXLAN.FRR == nil {
			continue
		}
		have := other.Spec.ExternalVXLAN.FRR
		if have.VRF == want.VRF || have.TableID == want.TableID {
			return fmt.Errorf("FRR VRF/table must be unique between VPCs %s and %s", vpc.Name, other.Name)
		}
	}
	return nil
}

func (c *Controller) externalVXLANNodeGateway(spec kubeovnv1.ExternalVXLANGatewayNode, node *corev1.Node) (ovs.ExternalVXLANRouterGateway, error) {
	var gateway ovs.ExternalVXLANRouterGateway
	ip := node.Annotations[util.ExternalVXLANIPAnnotation]
	address, err := netip.ParseAddr(ip)
	if err != nil || !address.Is4() || !address.IsGlobalUnicast() {
		return gateway, fmt.Errorf("node %s needs a valid %s", node.Name, util.ExternalVXLANIPAnnotation)
	}
	mac := node.Annotations[util.ExternalVXLANMACAnnotation]
	if err := util.ValidateExternalVXLANMAC(mac); err != nil {
		return gateway, err
	}
	nodes, err := c.nodesLister.List(labels.Everything())
	if err != nil {
		return gateway, err
	}
	for _, other := range nodes {
		if other.Name == node.Name {
			continue
		}
		if other.Annotations[util.ExternalVXLANIPAnnotation] == ip || strings.EqualFold(other.Annotations[util.ExternalVXLANMACAnnotation], mac) {
			return gateway, fmt.Errorf("nodes %s and %s have duplicate external VTEP IP or Router MAC", node.Name, other.Name)
		}
	}
	gateway = ovs.ExternalVXLANRouterGateway{
		Node: node.Name, MAC: strings.ToLower(mac), TransitCIDR: spec.TransitCIDR, RoutingPort: spec.RoutingPort,
		Active: util.ExternalVXLANNodeReady(node) && (spec.Egress == nil || *spec.Egress),
	}
	return gateway, nil
}

// Periodic reconciliation also handles gateway Node/chassis changes and NB drift.
func (c *Controller) resyncExternalVXLAN() {
	vpcs, err := c.vpcsLister.List(labels.Everything())
	if err != nil {
		klog.ErrorS(err, "List VPCs for external VXLAN reconciliation")
		return
	}
	for _, vpc := range vpcs {
		if vpc.Spec.ExternalVXLAN != nil {
			c.addOrUpdateVpcQueue.Add(vpc.Name)
		}
	}
	subnets, err := c.subnetsLister.List(labels.Everything())
	if err != nil {
		klog.ErrorS(err, "List subnets for external VXLAN reconciliation")
		return
	}
	for _, subnet := range subnets {
		if subnet.Spec.ExternalVXLAN != nil {
			c.enqueueSubnetReconcile(subnet.Name)
		}
	}
	if err := c.cleanupExternalVXLANOrphans(); err != nil {
		klog.ErrorS(err, "Clean up external VXLAN configuration without an API owner")
	}
}

// Recover even if a process stopped after writing NB but before recording status.
func (c *Controller) cleanupExternalVXLANOrphans() error {
	switches, err := c.OVNNbClient.ListLogicalSwitch(true, func(row *ovnnb.LogicalSwitch) bool {
		return row.ExternalIDs[util.ExternalVXLANOwner] == row.Name
	})
	if err != nil {
		return err
	}
	for _, ls := range switches {
		if err := c.cleanupExternalVXLANOrphan(ls.Name); err != nil {
			return err
		}
	}
	return nil
}

func (c *Controller) cleanupExternalVXLANOrphan(lsName string) error {
	// Re-read desired state under the same key lock as ordinary reconciliation.
	// Otherwise a queued cleanup can remove a freshly recreated attachment.
	if name, transit := strings.CutPrefix(lsName, "evx-transit-"); transit {
		c.vpcKeyMutex.LockKey(name)
		defer func() { _ = c.vpcKeyMutex.UnlockKey(name) }()
		vpc, err := c.vpcsLister.Get(name)
		if err != nil && !k8serrors.IsNotFound(err) {
			return err
		}
		if vpc != nil && vpc.Spec.ExternalVXLAN != nil {
			return nil
		}
		return c.OVNNbClient.ReconcileExternalVXLANRouter(name, nil, nil)
	}
	c.subnetKeyMutex.LockKey(lsName)
	defer func() { _ = c.subnetKeyMutex.UnlockKey(lsName) }()
	subnet, err := c.subnetsLister.Get(lsName)
	if err != nil && !k8serrors.IsNotFound(err) {
		return err
	}
	if subnet != nil && subnet.Spec.ExternalVXLAN != nil {
		return nil
	}
	return c.OVNNbClient.ReconcileExternalVXLANSwitch(lsName, nil)
}
