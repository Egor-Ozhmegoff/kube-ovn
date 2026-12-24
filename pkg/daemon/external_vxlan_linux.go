package daemon

import (
	"context"
	"errors"
	"fmt"
	"net"
	"regexp"
	"time"

	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/version"
	"k8s.io/klog/v2"

	kubeovnv1 "github.com/kubeovn/kube-ovn/pkg/apis/kubeovn/v1"
	"github.com/kubeovn/kube-ovn/pkg/ovs"
	"github.com/kubeovn/kube-ovn/pkg/util"
)

var externalVXLANVersion = regexp.MustCompile(`[0-9]+\.[0-9]+\.[0-9]+`)

// syncExternalVXLAN validates the host FRR contract without mutating host state.
func (c *Controller) syncExternalVXLAN() {
	if err := c.reconcileExternalVXLAN(); err != nil {
		klog.ErrorS(err, "Reconcile external VXLAN")
	}
}

type evpnAttachment struct {
	config  *kubeovnv1.ExternalVXLANFRR
	gateway *kubeovnv1.ExternalVXLANGatewayNode
}

func externalVXLANPlan(node string, subnets []kubeovnv1.Subnet, vpcs []kubeovnv1.Vpc) (map[uint32]evpnAttachment, error) {
	plan := map[uint32]evpnAttachment{}
	local := map[string]*kubeovnv1.ExternalVXLANGateway{}
	for _, vpc := range vpcs {
		gateway := util.ExternalVXLANGatewayForNode(&vpc, node)
		if gateway == nil {
			continue
		}
		config := vpc.Spec.ExternalVXLAN
		if err := util.ValidateExternalVXLANGateway(config); err != nil {
			return nil, err
		}
		if _, exists := plan[config.VNI]; exists {
			return nil, fmt.Errorf("duplicate external VXLAN VNI %d", config.VNI)
		}
		local[vpc.Name] = config
		plan[config.VNI] = evpnAttachment{config.FRR, gateway}
	}
	for _, subnet := range subnets {
		config := subnet.Spec.ExternalVXLAN
		parent := local[subnet.Spec.Vpc]
		if config == nil || parent == nil || !subnet.DeletionTimestamp.IsZero() {
			continue
		}
		if err := util.ValidateExternalVXLANSubnet(subnet); err != nil {
			return nil, err
		}
		if err := util.ValidateExternalVXLANMembership(config, parent); err != nil {
			return nil, err
		}
		if _, exists := plan[config.VNI]; exists {
			return nil, fmt.Errorf("duplicate external VXLAN VNI %d", config.VNI)
		}
		plan[config.VNI] = evpnAttachment{config.FRR, nil}
	}
	return plan, nil
}

func (c *Controller) reconcileExternalVXLAN() (retErr error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	node, err := c.config.KubeClient.CoreV1().Nodes().Get(ctx, c.config.NodeName, metav1.GetOptions{})
	if k8serrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	validated := ""
	defer func() {
		retErr = c.finishExternalVXLANValidation(node, validated, retErr)
	}()
	localIP := node.Annotations[util.ExternalVXLANIPAnnotation]
	if localIP == "" {
		return nil
	}
	ip := net.ParseIP(localIP)
	if ip == nil || ip.To4() == nil || !ip.IsGlobalUnicast() {
		return fmt.Errorf("invalid external VXLAN local IPv4 %q", localIP)
	}
	subnets, vpcs, err := externalVXLANResources(ctx, c.config.KubeOvnClient)
	if err != nil {
		return err
	}
	plan, err := externalVXLANPlan(node.Name, subnets, vpcs)
	if err != nil {
		return err
	}
	if len(plan) == 0 {
		return nil
	}
	if err := c.validateExternalVXLANFRR(plan, localIP, node.Annotations[util.ExternalVXLANMACAnnotation]); err != nil {
		return err
	}
	validated, err = util.ExternalVXLANHostContract(node, subnets, vpcs)
	return err
}

func (c *Controller) checkExternalVXLANRuntime(localIP string) error {
	lease, err := c.config.getOpenVSwitchExternalID("ovn-ipsec-protection-lease")
	if err != nil {
		return err
	}
	if lease != "" {
		return errors.New("external VXLAN cannot be combined with IPsec protection")
	}
	for component, minimum := range map[string]string{ovs.OvnController: "26.3.3", ovs.OvsVswitchd: "3.7.1"} {
		output, err := ovs.Appctl(component, "version")
		if err != nil {
			return err
		}
		actual, err := version.ParseGeneric(externalVXLANVersion.FindString(output))
		if err != nil || actual.LessThan(version.MustParseGeneric(minimum)) {
			return fmt.Errorf("external VXLAN requires %s >= %s, got %q", component, minimum, output)
		}
	}
	bridges, err := c.listVswitchBridges(false, nil)
	if err != nil {
		return err
	}
	for _, bridge := range bridges {
		if bridge.Name == "br-int" && bridge.DatapathType != "" && bridge.DatapathType != "system" {
			return errors.New("external VXLAN requires the kernel OVS datapath")
		}
	}
	encap, err := c.config.getOpenVSwitchExternalID("ovn-encap-type")
	if err != nil {
		return err
	}
	if encap != "geneve" {
		return fmt.Errorf("expected Geneve encapsulation on EVPN gateway, got %q", encap)
	}
	addresses, err := netlink.AddrList(nil, unix.AF_INET)
	if err != nil {
		return err
	}
	found := false
	for _, address := range addresses {
		found = found || address.IP.Equal(net.ParseIP(localIP))
	}
	if !found {
		return fmt.Errorf("external VTEP %s must already be configured on the node", localIP)
	}

	return nil
}
