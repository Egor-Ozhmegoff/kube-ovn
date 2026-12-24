package controller

import (
	"fmt"
	"os"
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"

	kubeovnv1 "github.com/kubeovn/kube-ovn/pkg/apis/kubeovn/v1"
	"github.com/kubeovn/kube-ovn/pkg/ovs"
	"github.com/kubeovn/kube-ovn/pkg/util"
)

func TestExternalVXLANVRFIsolation(t *testing.T) {
	a, b := labVpc(220), labVpc(230)
	fc, err := newFakeControllerWithOptions(t, &FakeControllerOptions{Vpcs: []*kubeovnv1.Vpc{a, b}})
	require.NoError(t, err)
	c := fc.fakeController
	require.NoError(t, c.validateExternalVXLANFRRIsolation(a))
	for _, field := range []string{"table", "name", "vni"} {
		conflict := a.DeepCopy()
		switch field {
		case "table":
			conflict.Spec.ExternalVXLAN.FRR.TableID = 230
		case "name":
			conflict.Spec.ExternalVXLAN.FRR.VRF = "vrf230"
		case "vni":
			conflict.Spec.ExternalVXLAN.VNI = 230
		}
		require.ErrorContains(t, c.validateExternalVXLANVpc(conflict), "tenant230")
	}
}

func labFRR(table, vni uint32) *kubeovnv1.ExternalVXLANFRR {
	return &kubeovnv1.ExternalVXLANFRR{
		TableID: table, VRF: fmt.Sprintf("vrf%d", table),
		Bridge: fmt.Sprintf("evb%d", vni), VXLAN: fmt.Sprintf("evx%d", vni), ControlPort: 60000, Advertise: fmt.Sprintf("eva%d", vni),
	}
}

func labVpc(table uint32) *kubeovnv1.Vpc {
	return &kubeovnv1.Vpc{Name: fmt.Sprintf("tenant%d", table), Spec: kubeovnv1.VpcSpec{
		ExternalVXLAN: &kubeovnv1.ExternalVXLANGateway{
			VNI: table, FRR: labFRR(table, table),
			GatewayNodes: []kubeovnv1.ExternalVXLANGatewayNode{{
				Node: "hv1", TransitCIDR: fmt.Sprintf("169.254.%d.11/24", table), RoutingPort: fmt.Sprintf("lr-transit%d", table),
			}},
		},
	}}
}

// The disposable lab supplies real OVN databases and synthetic Kubernetes informers.
func TestExternalVXLANLinuxPeer(t *testing.T) {
	if os.Getenv("KUBE_OVN_EVPN_LAB") != "yes" {
		t.Skip("run via hack/dynamic-routing/lab.sh inside the disposable central container")
	}
	nb, err := ovs.NewOvnNbClient("tcp:127.0.0.1:6641", 5, 5, 0, 1)
	require.NoError(t, err)
	t.Cleanup(nb.Close)
	sb, err := ovs.NewOvnSbClient("tcp:127.0.0.1:6642", 5, 5, 0, 1)
	require.NoError(t, err)
	t.Cleanup(sb.Close)
	node := &corev1.Node{Name: "hv1", Annotations: map[string]string{
		util.ExternalVXLANIPAnnotation: "10.213.191.11", util.ExternalVXLANMACAnnotation: "02:ee:0b:00:00:00",
	}, Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}}}
	a, b := labVpc(220), labVpc(230)
	var subnets []kubeovnv1.Subnet
	for i, vpc := range []*kubeovnv1.Vpc{a, b} {
		table := vpc.Spec.ExternalVXLAN.VNI
		vni := []uint32{504221, 504231}[i]
		subnets = append(subnets, kubeovnv1.Subnet{Name: fmt.Sprintf("vm%d", table), Spec: kubeovnv1.SubnetSpec{
			Vpc: vpc.Name, CIDRBlock: []string{"172.16.133.0/28", "172.16.136.0/24"}[i],
			ExternalVXLAN: &kubeovnv1.ExternalVXLAN{VNI: vni, FRR: labFRR(table, vni), GatewayMAC: fmt.Sprintf("02:aa:00:%02x:00:01", table)},
		}})
	}
	proof, err := util.ExternalVXLANHostContract(node, subnets, []kubeovnv1.Vpc{*a, *b})
	require.NoError(t, err)
	node.Annotations[util.ExternalVXLANValidatedAnnotation] = proof
	fc, err := newFakeControllerWithOptions(t, &FakeControllerOptions{
		Vpcs: []*kubeovnv1.Vpc{a, b}, Nodes: []*corev1.Node{node}, Subnets: []*kubeovnv1.Subnet{&subnets[0], &subnets[1]},
	})
	require.NoError(t, err)
	c := fc.fakeController
	c.OVNNbClient, c.OVNSbClient = nb, sb
	for i, vpc := range []*kubeovnv1.Vpc{a, b} {
		require.NoError(t, c.validateExternalVXLANVpc(vpc))
		gateway, err := c.selectExternalVXLANGateway(vpc)
		require.NoError(t, err)
		require.NotNil(t, gateway)
		require.NoError(t, c.createVpcRouter(vpc.Name, false, vpc.Spec.ExternalVXLAN, gateway))
		require.NoError(t, c.reconcileExternalVXLANVpc(vpc, gateway))
		require.Equal(t, []string{"hv1"}, vpc.Status.ExternalVXLANReadyNodes)
		require.NoError(t, util.ValidateExternalVXLANSubnet(subnets[i]))
		require.NoError(t, nb.ReconcileExternalVXLANSwitch(subnets[i].Name, subnets[i].Spec.ExternalVXLAN))
	}
}
