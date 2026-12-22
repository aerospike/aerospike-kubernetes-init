package pkg

import (
	"slices"
	"strings"
	"testing"

	"github.com/go-logr/logr"

	asdbv1 "github.com/aerospike/aerospike-kubernetes-operator/v4/api/v1"
)

const serviceTemplate = `service {
        access-address    <access-address>
        access-port    3000
}`

func newTestInitParams(netInfo *networkInfo) *InitParams {
	return &InitParams{logger: logr.Discard(), networkInfo: netInfo}
}

func TestAdvertisableIPs(t *testing.T) {
	tests := []struct {
		name          string
		ips           []string
		want          []string
		advertiseIPv6 bool
		wantErr       bool
	}{
		{
			name: "flag off drops IPv6 and keeps order",
			ips:  []string{hostIPv4, hostIPv6, "10.0.0.2"},
			want: []string{hostIPv4, "10.0.0.2"},
		},
		{
			name: "flag off keeps DNS names",
			ips:  []string{"node.example.com", hostIPv6},
			want: []string{"node.example.com"},
		},
		{
			name:    "flag off with only IPv6 errors",
			ips:     []string{hostIPv6},
			wantErr: true,
		},
		{
			name: "no candidates is not an error",
			ips:  nil,
			want: []string{},
		},
		{
			name:          "flag on keeps everything in order",
			ips:           []string{hostIPv6, hostIPv4},
			advertiseIPv6: true,
			want:          []string{hostIPv6, hostIPv4},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			initp := newTestInitParams(&networkInfo{advertiseIPv6: tt.advertiseIPv6})

			got, err := initp.advertisableIPs(access, tt.ips)
			if (err != nil) != tt.wantErr {
				t.Fatalf("advertisableIPs() error = %v, wantErr %v", err, tt.wantErr)
			}

			if !tt.wantErr && !slices.Equal(got, tt.want) {
				t.Errorf("advertisableIPs() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestSubstituteEndpoint(t *testing.T) {
	tests := []struct {
		name                string
		networkType         asdbv1.AerospikeNetworkType
		loadBalancerAddress string
		podIPs              []string
		externalIPs         []string
		wantLines           []string
		wantEndpoints       []string
		advertiseIPv6       bool
		wantErr             bool
	}{
		{
			name:          "pod access, dual-stack, flag on: both families, primary first",
			networkType:   asdbv1.AerospikeNetworkTypePod,
			podIPs:        []string{podIPv4, podIPv6},
			advertiseIPv6: true,
			wantLines:     []string{"access-address    10.244.1.5", "access-address    fd00::5", "access-port    3000"},
			wantEndpoints: []string{"10.244.1.5:3000", "[fd00::5]:3000"},
		},
		{
			name:          "pod access, dual-stack, flag off: IPv4 only",
			networkType:   asdbv1.AerospikeNetworkTypePod,
			podIPs:        []string{podIPv6, podIPv4},
			wantLines:     []string{"access-address    10.244.1.5", "access-port    3000"},
			wantEndpoints: []string{"10.244.1.5:3000"},
		},
		{
			name:        "pod access, IPv6-only, flag off: error",
			networkType: asdbv1.AerospikeNetworkTypePod,
			podIPs:      []string{podIPv6},
			wantErr:     true,
		},
		{
			name:          "hostExternal, dual-stack, flag on: mapped port",
			networkType:   asdbv1.AerospikeNetworkTypeHostExternal,
			externalIPs:   []string{externalIPv4, externalIPv6},
			advertiseIPv6: true,
			wantLines:     []string{"access-address    34.0.0.1", "access-address    2600::1", "access-port    30000"},
			wantEndpoints: []string{"34.0.0.1:30000", "[2600::1]:30000"},
		},
		{
			name:                "networkLoadBalancer, flag on: only the load balancer address, load balancer port",
			networkType:         asdbv1.AerospikeNetworkTypeNetworkLoadBalancer,
			loadBalancerAddress: "nlb.example.com",
			podIPs:              []string{podIPv4, podIPv6},
			advertiseIPv6:       true,
			wantLines:           []string{"access-address    nlb.example.com", "access-port    31000"},
			wantEndpoints:       []string{"nlb.example.com:31000"},
		},
		{
			name:                "networkLoadBalancer, IPv6 address, flag off: error",
			networkType:         asdbv1.AerospikeNetworkTypeNetworkLoadBalancer,
			loadBalancerAddress: externalIPv6,
			wantErr:             true,
		},
		{
			name:        "configured, node label missing: error",
			networkType: asdbv1.AerospikeNetworkTypeConfigured,
			wantErr:     true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			initp := newTestInitParams(&networkInfo{
				servicePort:             3000,
				mappedServicePort:       30000,
				loadBalancerServicePort: 31000,
				podIPs:                  tt.podIPs,
				externalIPs:             tt.externalIPs,
				advertiseIPv6:           tt.advertiseIPv6,
			})

			conf, err := initp.substituteEndpoint(
				tt.networkType, access, "", tt.loadBalancerAddress, nil, serviceTemplate,
			)
			if (err != nil) != tt.wantErr {
				t.Fatalf("substituteEndpoint() error = %v, wantErr %v", err, tt.wantErr)
			}

			if tt.wantErr {
				return
			}

			var gotLines []string

			for _, line := range strings.Split(conf, "\n") {
				if strings.HasPrefix(strings.TrimSpace(line), "access-") {
					gotLines = append(gotLines, strings.TrimSpace(line))
				}
			}

			if !slices.Equal(gotLines, tt.wantLines) {
				t.Errorf("conf lines = %q, want %q", gotLines, tt.wantLines)
			}

			if got := initp.getEndpoints(access); !slices.Equal(got, tt.wantEndpoints) {
				t.Errorf("getEndpoints() = %v, want %v", got, tt.wantEndpoints)
			}
		})
	}
}

func TestInsertAddresses(t *testing.T) {
	conf := "heartbeat {\n        mode    mesh\n}"
	want := "heartbeat {\n        address 10.0.0.1\n        address fd00::1\n        mode    mesh\n}"

	if got := insertAddresses(conf, "heartbeat", "address", []string{hostIPv4, hostIPv6}); got != want {
		t.Errorf("insertAddresses() = %q, want %q", got, want)
	}
}

func TestCheckPrimaryFamily(t *testing.T) {
	tests := []struct {
		name          string
		podIP         string
		advertiseIPv6 bool
		wantErr       bool
	}{
		{name: "IPv4 primary, flag off", podIP: podIPv4},
		{name: "IPv4 primary, flag on", podIP: podIPv4, advertiseIPv6: true},
		{name: "IPv6 primary, flag on", podIP: podIPv6, advertiseIPv6: true},
		{name: "IPv6 primary, flag off", podIP: podIPv6, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			initp := newTestInitParams(&networkInfo{podIPs: []string{tt.podIP}, advertiseIPv6: tt.advertiseIPv6})

			if err := initp.checkPrimaryFamily(); (err != nil) != tt.wantErr {
				t.Errorf("checkPrimaryFamily() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}
