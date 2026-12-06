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
	internalOnly := []corev1.NodeAddress{internalAddr(hostIPv4), internalAddr(hostIPv6)}
	externalIPv4Only := append(slices.Clone(internalOnly), externalAddr(externalIPv4))
	externalIPv6Only := append(slices.Clone(internalOnly), externalAddr(externalIPv6))

	tests := []struct {
		node          *corev1.Node
		name          string
		hostIP        string
		wantInternal  []string
		wantExternal  []string
		advertiseIPv6 bool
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
			name:          "IPv6-only node returns its external IP",
			node:          newNode(nil, internalAddr(hostIPv6), externalAddr(externalIPv6)),
			hostIP:        hostIPv6,
			advertiseIPv6: true,
			wantInternal:  []string{hostIPv6},
			wantExternal:  []string{externalIPv6},
		},
		{
			name:          "dual-stack node listing IPv6 first, IPv4 primary",
			node:          newNode(nil, dualStackAddresses...),
			hostIP:        hostIPv4,
			advertiseIPv6: true,
			wantInternal:  []string{hostIPv4, hostIPv6},
			wantExternal:  []string{externalIPv4, externalIPv6},
		},
		{
			name:          "dual-stack node, IPv6 primary",
			node:          newNode(nil, dualStackAddresses...),
			hostIP:        hostIPv6,
			advertiseIPv6: true,
			wantInternal:  []string{hostIPv6, hostIPv4},
			wantExternal:  []string{externalIPv6, externalIPv4},
		},
		{
			name:          "dual-stack node without external IPs falls back to internal IPs",
			node:          newNode(nil, internalOnly...),
			hostIP:        hostIPv4,
			advertiseIPv6: true,
			wantInternal:  []string{hostIPv4, hostIPv6},
			wantExternal:  []string{hostIPv4, hostIPv6},
		},
		{
			name:          "only IPv6 external IP, IPv4 primary: no internal IPv4 ahead of it",
			node:          newNode(nil, externalIPv6Only...),
			hostIP:        hostIPv4,
			advertiseIPv6: true,
			wantInternal:  []string{hostIPv4, hostIPv6},
			wantExternal:  []string{externalIPv6},
		},
		{
			// advertisableIPs drops the IPv6 external IP later, leaving hostIP as before IPv6 support.
			name:         "only IPv6 external IP, IPv4 primary, flag off: IPv4 falls back to hostIP",
			node:         newNode(nil, externalIPv6Only...),
			hostIP:       hostIPv4,
			wantInternal: []string{hostIPv4, hostIPv6},
			wantExternal: []string{hostIPv4, externalIPv6},
		},
		{
			name:          "only IPv4 external IP, IPv4 primary: no internal IPv6 after it",
			node:          newNode(nil, externalIPv4Only...),
			hostIP:        hostIPv4,
			advertiseIPv6: true,
			wantInternal:  []string{hostIPv4, hostIPv6},
			wantExternal:  []string{externalIPv4},
		},
		{
			name:          "only IPv6 external IP, IPv6 primary: no internal IPv4 after it",
			node:          newNode(nil, externalIPv6Only...),
			hostIP:        hostIPv6,
			advertiseIPv6: true,
			wantInternal:  []string{hostIPv6, hostIPv4},
			wantExternal:  []string{externalIPv6},
		},
		{
			name:          "only IPv4 external IP, IPv6 primary: no internal IPv6 ahead of it",
			node:          newNode(nil, externalIPv4Only...),
			hostIP:        hostIPv6,
			advertiseIPv6: true,
			wantInternal:  []string{hostIPv6, hostIPv4},
			wantExternal:  []string{externalIPv4},
		},
		{
			name:         "only IPv4 external IP, flag off",
			node:         newNode(nil, externalIPv4Only...),
			hostIP:       hostIPv4,
			wantInternal: []string{hostIPv4, hostIPv6},
			wantExternal: []string{externalIPv4},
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

			internalIPs, externalIPs, _, _, err := getHostIPS(context.TODO(), k8sClient, tt.hostIP, tt.advertiseIPv6)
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

	_, _, accessIP, alternateAccessIP, err := getHostIPS(context.TODO(), k8sClient, hostIPv4, false)
	if err != nil {
		t.Fatalf("getHostIPS() error = %v", err)
	}

	if accessIP != "fd00::10" || alternateAccessIP != "2600::10" {
		t.Errorf("configured IPs = %q, %q, want fd00::10, 2600::10", accessIP, alternateAccessIP)
	}
}

func TestResolvePodIPs(t *testing.T) {
	statusPodIPs := []corev1.PodIP{{IP: podIPv4}, {IP: podIPv6}}

	tests := []struct {
		name          string
		envPodIPs     string
		statusPodIPs  []corev1.PodIP
		want          []string
		advertiseIPv6 bool
		wantErr       bool
	}{
		{
			name:      "env set: both families, order kept",
			envPodIPs: podIPv6 + "," + podIPv4,
			want:      []string{podIPv6, podIPv4},
		},
		{
			name:         "env set: preferred over the pod status",
			envPodIPs:    podIPv4,
			statusPodIPs: []corev1.PodIP{{IP: "10.244.9.9"}},
			want:         []string{podIPv4},
		},
		{
			name:      "env set: spaces and empty entries ignored",
			envPodIPs: " " + podIPv4 + ", ," + podIPv6,
			want:      []string{podIPv4, podIPv6},
		},
		{
			name:         "env not set: pod status",
			statusPodIPs: statusPodIPs,
			want:         []string{podIPv4, podIPv6},
		},
		{
			name: "env not set, status not published: primary pod IP",
			want: []string{podIPv4},
		},
		{
			name:          "env not set, status not published, advertise-ipv6: error",
			advertiseIPv6: true,
			wantErr:       true,
		},
		{
			name:          "env not set, status published, advertise-ipv6: pod status",
			statusPodIPs:  statusPodIPs,
			advertiseIPv6: true,
			want:          []string{podIPv4, podIPv6},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := resolvePodIPs(tt.envPodIPs, tt.statusPodIPs, podIPv4, tt.advertiseIPv6)
			if (err != nil) != tt.wantErr {
				t.Fatalf("resolvePodIPs() error = %v, wantErr %v", err, tt.wantErr)
			}

			if !tt.wantErr && !slices.Equal(got, tt.want) {
				t.Errorf("resolvePodIPs() = %v, want %v", got, tt.want)
			}
		})
	}
}
