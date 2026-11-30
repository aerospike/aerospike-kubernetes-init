package pkg

import (
	"context"
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

const (
	hostIPv4     = "10.0.0.1"
	hostIPv6     = "fd00::1"
	externalIPv4 = "34.0.0.1"
	externalIPv6 = "2600::1"
	podIPv4      = "10.244.1.5"
	podIPv6      = "fd00::5"
)

func newNode(labels map[string]string, addresses ...corev1.NodeAddress) *corev1.Node {
	return &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "node-1", Labels: labels},
		Status:     corev1.NodeStatus{Addresses: addresses},
	}
}

func internalAddr(ip string) corev1.NodeAddress {
	return corev1.NodeAddress{Type: corev1.NodeInternalIP, Address: ip}
}

func externalAddr(ip string) corev1.NodeAddress {
	return corev1.NodeAddress{Type: corev1.NodeExternalIP, Address: ip}
}

func TestGetHostIPS(t *testing.T) {
	dualStackAddresses := []corev1.NodeAddress{
		internalAddr(hostIPv6), internalAddr(hostIPv4), externalAddr(externalIPv6), externalAddr(externalIPv4),
	}

	tests := []struct {
		node         *corev1.Node
		name         string
		hostIP       string
		wantInternal []string
		wantExternal []string
	}{
		{
			name:         "IPv4-only node",
			node:         newNode(nil, internalAddr(hostIPv4), externalAddr(externalIPv4)),
			hostIP:       hostIPv4,
			wantInternal: []string{hostIPv4},
			wantExternal: []string{externalIPv4},
		},
		{
			name:         "IPv4-only node without external IP falls back to hostIP",
			node:         newNode(nil, internalAddr(hostIPv4)),
			hostIP:       hostIPv4,
			wantInternal: []string{hostIPv4},
			wantExternal: []string{hostIPv4},
		},
		{
			name:         "IPv6-only node returns its external IP",
			node:         newNode(nil, internalAddr(hostIPv6), externalAddr(externalIPv6)),
			hostIP:       hostIPv6,
			wantInternal: []string{hostIPv6},
			wantExternal: []string{externalIPv6},
		},
		{
			name:         "dual-stack node listing IPv6 first, IPv4 primary",
			node:         newNode(nil, dualStackAddresses...),
			hostIP:       hostIPv4,
			wantInternal: []string{hostIPv4, hostIPv6},
			wantExternal: []string{externalIPv4, externalIPv6},
		},
		{
			name:         "dual-stack node, IPv6 primary",
			node:         newNode(nil, dualStackAddresses...),
			hostIP:       hostIPv6,
			wantInternal: []string{hostIPv6, hostIPv4},
			wantExternal: []string{externalIPv6, externalIPv4},
		},
		{
			name:         "dual-stack node without external IPs",
			node:         newNode(nil, internalAddr(hostIPv4), internalAddr(hostIPv6)),
			hostIP:       hostIPv4,
			wantInternal: []string{hostIPv4, hostIPv6},
			wantExternal: []string{hostIPv4, hostIPv6},
		},
		{
			name:         "dual-stack node without IPv6 external IP falls back to IPv6 internal IP",
			node:         newNode(nil, internalAddr(hostIPv4), internalAddr(hostIPv6), externalAddr(externalIPv4)),
			hostIP:       hostIPv4,
			wantInternal: []string{hostIPv4, hostIPv6},
			wantExternal: []string{externalIPv4, hostIPv6},
		},
		{
			name:         "dual-stack node, IPv6 primary, without IPv4 external IP falls back to IPv4 internal IP",
			node:         newNode(nil, internalAddr(hostIPv6), internalAddr(hostIPv4), externalAddr(externalIPv6)),
			hostIP:       hostIPv6,
			wantInternal: []string{hostIPv6, hostIPv4},
			wantExternal: []string{externalIPv6, hostIPv4},
		},
		{
			name:         "no node matches hostIP",
			node:         newNode(nil, internalAddr("10.0.0.2")),
			hostIP:       hostIPv4,
			wantInternal: []string{hostIPv4},
			wantExternal: []string{hostIPv4},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			k8sClient := fake.NewClientBuilder().WithObjects(tt.node).Build()

			internalIPs, externalIPs, _, _, err := getHostIPS(context.TODO(), k8sClient, tt.hostIP)
			if err != nil {
				t.Fatalf("getHostIPS() error = %v", err)
			}

			if !slices.Equal(internalIPs, tt.wantInternal) {
				t.Errorf("internalIPs = %v, want %v", internalIPs, tt.wantInternal)
			}

			if !slices.Equal(externalIPs, tt.wantExternal) {
				t.Errorf("externalIPs = %v, want %v", externalIPs, tt.wantExternal)
			}
		})
	}
}

func TestGetHostIPSConfiguredLabels(t *testing.T) {
	node := newNode(map[string]string{
		configuredAccessIPLabel:          "fd00::10",
		configuredAlternateAccessIPLabel: "2600::10",
	}, internalAddr(hostIPv4))
	k8sClient := fake.NewClientBuilder().WithObjects(node).Build()

	_, _, accessIP, alternateAccessIP, err := getHostIPS(context.TODO(), k8sClient, hostIPv4)
	if err != nil {
		t.Fatalf("getHostIPS() error = %v", err)
	}

	if accessIP != "fd00::10" || alternateAccessIP != "2600::10" {
		t.Errorf("configured IPs = %q, %q, want fd00::10, 2600::10", accessIP, alternateAccessIP)
	}
}
