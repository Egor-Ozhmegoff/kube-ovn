package controller

import (
	"testing"

	nadv1 "github.com/k8snetworkplumbingwg/network-attachment-definition-client/pkg/apis/k8s.cni.cncf.io/v1"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	kubeovnv1 "github.com/kubeovn/kube-ovn/pkg/apis/kubeovn/v1"
	"github.com/kubeovn/kube-ovn/pkg/ovsdb/ovnsb"
	"github.com/kubeovn/kube-ovn/pkg/util"
)

func TestExternalVXLANSecondaryAttachment(t *testing.T) {
	const provider = "vm-net.kubevirt-networks.ovn"
	subnet := &kubeovnv1.Subnet{Name: "vm-net", Spec: kubeovnv1.SubnetSpec{
		Vpc: "tenant", Provider: provider, CIDRBlock: "172.16.136.0/24", Gateway: "172.16.136.1",
		ExternalVXLAN: &kubeovnv1.ExternalVXLAN{VNI: 504231, GatewayMAC: "02:aa:00:e6:00:01"},
	}}
	pod := &corev1.Pod{Name: "vm", Namespace: "default", Annotations: map[string]string{
		nadv1.NetworkAttachmentAnnot: `[{"name":"vm-net","namespace":"kubevirt-networks","interface":"net1"}]`,
	}}
	fake, err := newFakeControllerWithOptions(t, &FakeControllerOptions{
		Subnets: []*kubeovnv1.Subnet{subnet},
		NetworkAttachments: []*nadv1.NetworkAttachmentDefinition{{
			Name: "vm-net", Namespace: "kubevirt-networks",
			Spec: nadv1.NetworkAttachmentDefinitionSpec{Config: `{"cniVersion":"0.3.1","name":"vm-net","type":"kube-ovn","provider":"vm-net.kubevirt-networks.ovn"}`},
		}},
	})
	require.NoError(t, err)
	nets, err := fake.fakeController.getPodAttachmentNet(pod)
	require.NoError(t, err)
	require.Len(t, nets, 1)
	require.Equal(t, providerTypeOriginal, nets[0].Type)
	require.Equal(t, provider, nets[0].ProviderName)
	require.Equal(t, "net1", nets[0].InterfaceName)
	require.Equal(t, subnet.Name, nets[0].Subnet.Name)
	require.NoError(t, fake.fakeController.ipam.AddOrUpdateSubnet(subnet.Name, subnet.Spec.CIDRBlock, subnet.Spec.Gateway, nil))
	ip, _, mac, err := fake.fakeController.ipam.GetRandomAddress("default/vm", "vm.default."+provider, nil, subnet.Name, "", nil, true)
	require.NoError(t, err)
	require.NotEmpty(t, ip)
	require.NotEmpty(t, mac)
	fake.fakeController.ipam.ReleaseAddressByPod("default/vm", subnet.Name)
	// Deletion must still resolve the provider if Multus removes its NAD first.
	pod.DeletionTimestamp = &metav1.Time{Time: metav1.Now().Time}
	require.NoError(t, fake.fakeInformers.netAttachInformer.GetStore().Delete(&nadv1.NetworkAttachmentDefinition{Name: "vm-net", Namespace: "kubevirt-networks"}))
	nets, err = fake.fakeController.getPodAttachmentNet(pod)
	require.NoError(t, err)
	require.Len(t, nets, 1)
	require.Equal(t, provider, nets[0].ProviderName)
	require.Equal(t, subnet.Name, nets[0].Subnet.Name)
}

func TestExternalVXLANFRRGatewayReadiness(t *testing.T) {
	config := &kubeovnv1.ExternalVXLANGateway{
		VNI:          220,
		FRR:          &kubeovnv1.ExternalVXLANFRR{Bridge: "cp220", VXLAN: "cpvx220", ControlPort: 60000, Advertise: "adv220", VRF: "vrf220", TableID: 220},
		GatewayNodes: []kubeovnv1.ExternalVXLANGatewayNode{{Node: "worker-1", TransitCIDR: "169.254.220.11/24", RoutingPort: "native-220-worker-1"}},
	}
	node := &corev1.Node{Name: "worker-1", Annotations: map[string]string{
		util.ExternalVXLANIPAnnotation: "10.110.191.11", util.ExternalVXLANMACAnnotation: "02:ee:0b:00:00:00",
	}, Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}}}
	vpc := &kubeovnv1.Vpc{Name: "tenant", Spec: kubeovnv1.VpcSpec{ExternalVXLAN: config}}
	proof, err := util.ExternalVXLANHostContract(node, nil, []kubeovnv1.Vpc{*vpc})
	require.NoError(t, err)
	node.Annotations[util.ExternalVXLANValidatedAnnotation] = proof
	fake, err := newFakeControllerWithOptions(t, &FakeControllerOptions{Nodes: []*corev1.Node{node}, Vpcs: []*kubeovnv1.Vpc{vpc}})
	require.NoError(t, err)
	fake.mockOvnSbClient.EXPECT().GetChassisByHost(node.Name).Return(&ovnsb.Chassis{Name: "hv1"}, nil).Times(2)
	for _, status := range []corev1.ConditionStatus{corev1.ConditionTrue, corev1.ConditionUnknown, corev1.ConditionTrue} {
		node = node.DeepCopy()
		node.Status.Conditions[0].Status = status
		require.NoError(t, fake.fakeInformers.nodeInformer.Informer().GetStore().Update(node))
		gw, err := fake.fakeController.selectExternalVXLANGateway(vpc)
		require.NoError(t, err)
		require.Equal(t, status == corev1.ConditionTrue, gw != nil)
		fake.mockOvnClient.EXPECT().ReconcileExternalVXLANRouter("tenant", gw, config).Return(nil)
		require.NoError(t, fake.fakeController.reconcileExternalVXLANVpc(vpc, gw))
		require.Equal(t, status == corev1.ConditionTrue, len(vpc.Status.ExternalVXLANReadyNodes) == 1)
	}
}

func TestExternalVXLANNodeGatewayIdentity(t *testing.T) {
	node := &corev1.Node{Name: "worker-1", Annotations: map[string]string{
		util.ExternalVXLANIPAnnotation: "10.110.191.11", util.ExternalVXLANMACAnnotation: "02:ee:0b:00:00:00",
	}, Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}}}
	fake, err := newFakeControllerWithOptions(t, &FakeControllerOptions{Nodes: []*corev1.Node{node}})
	require.NoError(t, err)
	spec := kubeovnv1.ExternalVXLANGatewayNode{Node: node.Name, TransitCIDR: "169.254.220.11/24"}
	gateway, err := fake.fakeController.externalVXLANNodeGateway(spec, node)
	require.NoError(t, err)
	require.True(t, gateway.Active)
	require.Equal(t, node.Name, gateway.Node)
	require.Equal(t, "02:ee:0b:00:00:00", gateway.MAC)
	spec.Egress = new(false)
	gateway, err = fake.fakeController.externalVXLANNodeGateway(spec, node)
	require.NoError(t, err)
	require.False(t, gateway.Active, "egress:false excludes a gateway")
	spec.Egress = nil
	node.Status.Conditions[0].Status = corev1.ConditionUnknown
	gateway, err = fake.fakeController.externalVXLANNodeGateway(spec, node)
	require.NoError(t, err)
	require.False(t, gateway.Active)
}

func TestExternalVXLANGatewayRequiresHostValidation(t *testing.T) {
	vpc := labVpc(220)
	node := &corev1.Node{Name: "hv1", Annotations: map[string]string{
		util.ExternalVXLANIPAnnotation: "10.213.191.11", util.ExternalVXLANMACAnnotation: "02:ee:0b:00:00:00",
	}, Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}}}
	subnet := &kubeovnv1.Subnet{Name: "vm", Spec: kubeovnv1.SubnetSpec{Vpc: vpc.Name, ExternalVXLAN: &kubeovnv1.ExternalVXLAN{VNI: 504221, FRR: labFRR(220, 504221)}}}
	fc, err := newFakeControllerWithOptions(t, &FakeControllerOptions{
		Nodes: []*corev1.Node{node}, Vpcs: []*kubeovnv1.Vpc{vpc}, Subnets: []*kubeovnv1.Subnet{subnet},
	})
	require.NoError(t, err)
	gateway, err := fc.fakeController.selectExternalVXLANGateway(vpc)
	require.NoError(t, err)
	require.Nil(t, gateway)
	proof, err := util.ExternalVXLANHostContract(node, []kubeovnv1.Subnet{*subnet}, []kubeovnv1.Vpc{*vpc})
	require.NoError(t, err)
	node.Annotations[util.ExternalVXLANValidatedAnnotation] = proof
	require.NoError(t, fc.fakeInformers.nodeInformer.Informer().GetStore().Update(node.DeepCopy()))
	fc.mockOvnSbClient.EXPECT().GetChassisByHost("hv1").Return(&ovnsb.Chassis{Name: "gateway"}, nil)
	gateway, err = fc.fakeController.selectExternalVXLANGateway(vpc)
	require.NoError(t, err)
	require.NotNil(t, gateway)
	require.Equal(t, "hv1", gateway.Node)
}

func TestExternalVXLANReadyNodesPersistThroughVpcReconciliation(t *testing.T) {
	config := &kubeovnv1.ExternalVXLANGateway{VNI: 220, GatewayNodes: []kubeovnv1.ExternalVXLANGatewayNode{{Node: "worker-1", TransitCIDR: "169.254.220.11/24", RoutingPort: "native-220-worker-1"}}, FRR: &kubeovnv1.ExternalVXLANFRR{Bridge: "cp220", VXLAN: "cpvx220", ControlPort: 60000, Advertise: "adv220", VRF: "vrf220", TableID: 220}}
	vpc := &kubeovnv1.Vpc{Name: "tenant", Finalizers: []string{util.KubeOVNControllerFinalizer}, Spec: kubeovnv1.VpcSpec{ExternalVXLAN: config}}
	node := &corev1.Node{Name: "worker-1", Annotations: map[string]string{
		util.ExternalVXLANIPAnnotation: "10.110.191.11", util.ExternalVXLANMACAnnotation: "02:ee:0b:00:00:00",
	}, Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}}}
	proof, err := util.ExternalVXLANHostContract(node, nil, []kubeovnv1.Vpc{*vpc})
	require.NoError(t, err)
	node.Annotations[util.ExternalVXLANValidatedAnnotation] = proof
	fc, err := newFakeControllerWithOptions(t, &FakeControllerOptions{Vpcs: []*kubeovnv1.Vpc{vpc}, Nodes: []*corev1.Node{node}})
	require.NoError(t, err)
	controller := fc.fakeController
	controller.config.ClusterRouter = "other-router"
	controller.config.EnableEipSnat = false
	fc.mockOvnSbClient.EXPECT().GetChassisByHost("worker-1").Return(&ovnsb.Chassis{Name: "hv1"}, nil)
	fc.mockOvnClient.EXPECT().CreateLogicalRouterWithOptions("tenant", gomock.Any()).Return(nil)
	fc.mockOvnClient.EXPECT().ReconcileExternalVXLANRouter("tenant", gomock.Not(gomock.Nil()), config).Return(nil)
	fc.mockOvnClient.EXPECT().ListLogicalRouterStaticRoutes("tenant", nil, nil, "", gomock.Any()).Return(nil, nil)
	fc.mockOvnClient.EXPECT().ListLogicalRouterPolicies("tenant", -1, nil, true).Return(nil, nil)
	fc.mockOvnClient.EXPECT().ReconcileBFDLogicalRouterPort("tenant", "bfd@tenant", nil, nil, false).Return(nil)
	require.NoError(t, controller.handleAddOrUpdateVpc("tenant"))
	got, err := controller.config.KubeOvnClient.KubeovnV1().Vpcs().Get(t.Context(), "tenant", metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, []string{"worker-1"}, got.Status.ExternalVXLANReadyNodes)
}
