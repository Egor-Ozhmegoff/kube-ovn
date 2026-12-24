package ovs

import (
	"testing"

	"github.com/stretchr/testify/require"

	kubeovnv1 "github.com/kubeovn/kube-ovn/pkg/apis/kubeovn/v1"
	"github.com/kubeovn/kube-ovn/pkg/util"
)

func TestExternalVXLANNativeGatewayLifecycle(t *testing.T) {
	client, _ := newTransactionRecordingNbClient(t)
	const router = "tenant"
	require.NoError(t, client.CreateLogicalRouter(router))
	config := &kubeovnv1.ExternalVXLANGateway{VNI: 220, FRR: &kubeovnv1.ExternalVXLANFRR{VRF: "vrf220", TableID: 220, Bridge: "br220", VXLAN: "vx220", Advertise: "adv220"}}
	gateway := &ExternalVXLANRouterGateway{Node: "gw1", Active: true, MAC: "02:ee:0b:00:00:00", Chassis: "hv1", TransitCIDR: "169.254.220.11/24", RoutingPort: "transit220"}
	transit := util.ExternalVXLANTransitSwitch(router)
	for range 2 {
		require.NoError(t, client.ReconcileExternalVXLANRouter(router, gateway, config))
	}
	lr, err := client.GetLogicalRouter(router, false)
	require.NoError(t, err)
	require.Equal(t, "220", lr.Options["dynamic-routing-vrf-id"])
	require.Empty(t, lr.StaticRoutes)
	port, err := client.GetLogicalRouterPort(externalVXLANRouterPort(router, "gw1"), false)
	require.NoError(t, err)
	require.Equal(t, "transit220", port.Options["dynamic-routing-port-name"])
	require.Len(t, port.GatewayChassis, 1)
	ls, err := client.GetLogicalSwitch(transit, false)
	require.NoError(t, err)
	require.Equal(t, "220", ls.OtherConfig["dynamic-routing-vni"])
	gateway.Node, gateway.Chassis, gateway.TransitCIDR = "gw2", "hv2", "169.254.220.13/24"
	require.NoError(t, client.ReconcileExternalVXLANRouter(router, gateway, config))
	old, err := client.GetLogicalRouterPort(port.Name, true)
	require.NoError(t, err)
	require.Nil(t, old)
	updated, err := client.GetLogicalRouterPort(externalVXLANRouterPort(router, "gw2"), false)
	require.NoError(t, err)
	require.Len(t, updated.GatewayChassis, 1)
	for range 2 {
		require.NoError(t, client.ReconcileExternalVXLANRouter(router, nil, nil))
	}
	lr, err = client.GetLogicalRouter(router, false)
	require.NoError(t, err)
	require.NotContains(t, lr.Options, "dynamic-routing")
}

func TestExternalVXLANNativeSwitch(t *testing.T) {
	client, _ := newTransactionRecordingNbClient(t)
	const name = "workloads"
	require.NoError(t, client.CreateBareLogicalSwitch(name))
	require.NoError(t, client.LogicalSwitchUpdateOtherConfig(name, "insert", map[string]string{"unrelated": "keep"}))
	config := &kubeovnv1.ExternalVXLAN{VNI: 504221, FRR: &kubeovnv1.ExternalVXLANFRR{Bridge: "br", VXLAN: "vx", Advertise: "adv"}}
	for range 2 {
		require.NoError(t, client.ReconcileExternalVXLANSwitch(name, config))
	}
	active, err := client.GetLogicalSwitch(name, false)
	require.NoError(t, err)
	require.Empty(t, active.Ports)
	require.Equal(t, "504221", active.OtherConfig["dynamic-routing-vni"])
	require.Equal(t, "br", active.OtherConfig["dynamic-routing-bridge-ifname"])
	require.Equal(t, "vx", active.OtherConfig["dynamic-routing-vxlan-ifname"])
	require.Equal(t, "adv", active.OtherConfig["dynamic-routing-advertise-ifname"])
	require.Equal(t, "fdb,ip", active.OtherConfig["dynamic-routing-redistribute"])
	require.NoError(t, client.ReconcileExternalVXLANSwitch(name, nil))
	ls, err := client.GetLogicalSwitch(name, false)
	require.NoError(t, err)
	require.Equal(t, map[string]string{"unrelated": "keep"}, ls.OtherConfig)
	require.NoError(t, client.LogicalSwitchUpdateOtherConfig(name, "insert", map[string]string{"dynamic-routing-vni": "10"}))
	require.ErrorContains(t, client.ReconcileExternalVXLANSwitch(name, config), "externally managed")
}
