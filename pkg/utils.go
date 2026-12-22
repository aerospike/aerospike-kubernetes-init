package pkg

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"

	"github.com/go-logr/logr"
	netattach "github.com/k8snetworkplumbingwg/network-attachment-definition-client/pkg/apis/k8s.cni.cncf.io/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/sets"
	"sigs.k8s.io/controller-runtime/pkg/client"

	asdbv1 "github.com/aerospike/aerospike-kubernetes-operator/v4/api/v1"
	"github.com/aerospike/aerospike-kubernetes-operator/v4/pkg/utils"
)

type globalAddressesAndPorts struct {
	globalAccessAddress             []string
	globalAlternateAccessAddress    []string
	globalTLSAccessAddress          []string
	globalTLSAlternateAccessAddress []string
	globalAccessPort                int32
	globalAlternateAccessPort       int32
	globalTLSAccessPort             int32
	globalTLSAlternateAccessPort    int32
}

type networkInfo struct {
	networkPolicy                         asdbv1.AerospikeNetworkPolicy
	configureAccessIP                     string
	configuredAlterAccessIP               string
	loadBalancerAlternateAccessAddress    string
	loadBalancerTLSAlternateAccessAddress string
	serviceTLSName                        string

	// All IP families, primary first.
	podIPs []string
	// hostIPs holds only MY_HOST_IP; a slice to match the fields around it.
	hostIPs     []string
	internalIPs []string
	externalIPs []string

	customAccessNetworkIPs             []string
	customTLSAccessNetworkIPs          []string
	customAlternateAccessNetworkIPs    []string
	customTLSAlternateAccessNetworkIPs []string
	customFabricNetworkIPs             []string
	customTLSFabricNetworkIPs          []string

	globalAddressesAndPorts globalAddressesAndPorts

	fabricPort           int32
	fabricTLSPort        int32
	servicePort          int32
	serviceTLSPort       int32
	mappedServicePort    int32
	mappedServiceTLSPort int32
	adminPort            int32
	adminTLSPort         int32
	mappedAdminPort      int32
	mappedAdminTLSPort   int32
	heartBeatPort        int32
	heartBeatTLSPort     int32

	// Ports advertised for networkLoadBalancer: the pod's NodePorts.
	loadBalancerServicePort    int32
	loadBalancerServiceTLSPort int32

	multiPodPerHost bool
	hostNetwork     bool
	advertiseIPv6   bool
}

const (
	configuredAccessIPLabel          = "aerospike.com/configured-access-address"
	configuredAlternateAccessIPLabel = "aerospike.com/configured-alternate-access-address"
	networkStatusAnnotation          = "k8s.v1.cni.cncf.io/network-status"

	// podIPsEnvVar holds every pod IP, comma separated, primary family first.
	podIPsEnvVar = "MY_POD_IPS"
)

func getNamespacedName(name, namespace string) types.NamespacedName {
	return types.NamespacedName{
		Name:      name,
		Namespace: namespace,
	}
}

func getCluster(ctx context.Context, k8sClient client.Client,
	clusterNamespacedName types.NamespacedName) (*asdbv1.AerospikeCluster, error) {
	aeroCluster := &asdbv1.AerospikeCluster{}
	if err := k8sClient.Get(ctx, clusterNamespacedName, aeroCluster); err != nil {
		return nil, err
	}

	return aeroCluster, nil
}

func (initp *InitParams) setNetworkInfo(ctx context.Context) error {
	initp.logger.Info("Gathering network related info")

	initp.networkInfo = &networkInfo{
		multiPodPerHost: asdbv1.GetBool(initp.aeroCluster.Spec.PodSpec.MultiPodPerHost),
		networkPolicy:   initp.aeroCluster.Spec.AerospikeNetworkPolicy,
		hostNetwork:     initp.aeroCluster.Spec.PodSpec.HostNetwork,
		podIPs:          []string{os.Getenv("MY_POD_IP")},
		hostIPs:         []string{os.Getenv("MY_HOST_IP")},
		internalIPs:     []string{os.Getenv("MY_HOST_IP")},
		advertiseIPv6:   asdbv1.GetAdvertiseIPv6(&initp.rack.AerospikeConfig),
		loadBalancerAlternateAccessAddress: initp.aeroCluster.Spec.
			AerospikeNetworkPolicy.LoadBalancerAlternateAccessAddress,
		loadBalancerTLSAlternateAccessAddress: initp.aeroCluster.Spec.
			AerospikeNetworkPolicy.LoadBalancerTLSAlternateAccessAddress,
	}

	asConfig := initp.aeroCluster.Spec.AerospikeConfig

	if serviceTLSName, serviceTLSPort := asdbv1.GetServiceTLSNameAndPort(asConfig); serviceTLSPort != nil {
		initp.networkInfo.serviceTLSPort = *serviceTLSPort
		initp.networkInfo.serviceTLSName = serviceTLSName
	}

	if servicePort := asdbv1.GetServicePort(asConfig); servicePort != nil {
		initp.networkInfo.servicePort = *servicePort
	}

	if _, adminTLSPort := asdbv1.GetAdminTLSNameAndPort(asConfig); adminTLSPort != nil {
		initp.networkInfo.adminTLSPort = *adminTLSPort
	}

	if adminPort := asdbv1.GetAdminPort(asConfig); adminPort != nil {
		initp.networkInfo.adminPort = *adminPort
	}

	if _, hbTLSPort := asdbv1.GetHeartbeatTLSNameAndPort(asConfig); hbTLSPort != nil {
		initp.networkInfo.heartBeatTLSPort = *hbTLSPort
	}

	if hbPort := asdbv1.GetHeartbeatPort(asConfig); hbPort != nil {
		initp.networkInfo.heartBeatPort = *hbPort
	}

	if _, fabricTLSPort := asdbv1.GetFabricTLSNameAndPort(asConfig); fabricTLSPort != nil {
		initp.networkInfo.fabricTLSPort = *fabricTLSPort
	}

	if fabricPort := asdbv1.GetFabricPort(asConfig); fabricPort != nil {
		initp.networkInfo.fabricPort = *fabricPort
	}

	if err := initp.setIPAndPorts(ctx); err != nil {
		return err
	}

	initp.logger.Info("Gathered network related info")

	return nil
}

func getNodeIDFromPodName(aeroCluster *asdbv1.AerospikeCluster, podName string) (nodeID string, err error) {
	// Derive rack ID and suffix from pod name
	rackID, rackRevision, err := utils.GetRackIDAndRevisionFromPodName(aeroCluster.Name, podName)
	if err != nil {
		return "", fmt.Errorf("failed to get nodeID from podName %s", podName)
	}

	parts := strings.Split(podName, "-")

	rackIDStr := fmt.Sprintf("%d", rackID)

	nodeIDInfix := "a"

	if rackRevision != "" {
		nodeIDInfix, err = determineNodeIDInfix(aeroCluster, rackID, podName, rackRevision)
		if err != nil {
			return "", err
		}
	}

	// nodeID: RackID + nodeIDInfix + Pod ordinal
	nodeID = rackIDStr + nodeIDInfix + parts[len(parts)-1]

	return nodeID, nil
}

// determineNodeIDInfix returns a single-character infix used in an Aerospike NodeID.
// Allowed infixes are the characters in the `allowed` constant: "b", "c", "d", "e", "f".
//
// Selection precedence:
//  1. If the pod with the same name already exists in `aeroCluster.Status.Pods`, reuse that pod's NodeID infix.
//  2. Otherwise, among pods in Status with the same `rackID`:
//     a. If a pod with the same `rackRevision` exists, reuse that infix.
//     b. If only other revision is present, avoid that revision's infix and pick any allowed infix that doesn't clash.
//  3. If no infix can be chosen by the above rules, return a deterministic default of "b".
//
// The function returns the chosen single-character infix as a string, or an error if status pod name parsing fails.
func determineNodeIDInfix(
	aeroCluster *asdbv1.AerospikeCluster, rackID int, podName,
	rackRevision string,
) (string, error) {
	const allowed = "bcdef"

	// If this pod already has a NodeID in status, reuse its infix directly
	if podStatus, ok := aeroCluster.Status.Pods[podName]; ok {
		return extractInfixFromNodeID(podStatus.Aerospike.NodeID, rackID), nil
	}

	// With at most 2 revisions: reuse same-revision infix if found; otherwise avoid the other revision's infix
	var (
		otherRevisionInfix byte
		otherRevisionFound bool
	)

	for name := range aeroCluster.Status.Pods {
		statusRackID, statusRackRevision, err := utils.GetRackIDAndRevisionFromPodName(aeroCluster.Name, name)
		if err != nil {
			return "", fmt.Errorf("failed to parse rack info from podName %s: %v", name, err)
		}

		if statusRackID != rackID {
			continue
		}

		infix := extractInfixFromNodeID(aeroCluster.Status.Pods[name].Aerospike.NodeID, statusRackID)

		if statusRackRevision == rackRevision {
			return infix, nil
		}

		otherRevisionInfix = infix[0]
		otherRevisionFound = true

		break
	}

	// Pick any allowed infix except the other revision's infix
	for i := 0; i < len(allowed); i++ {
		if !otherRevisionFound || allowed[i] != otherRevisionInfix {
			return string(allowed[i]), nil
		}
	}

	// Fallback: deterministic default
	return "b", nil
}

// extractInfixFromNodeID extracts the single-letter infix accounting for rackID length.
func extractInfixFromNodeID(nodeID string, rackID int) string {
	rackIDStr := fmt.Sprintf("%d", rackID)

	return nodeID[len(rackIDStr) : len(rackIDStr)+1]
}

func getRack(logger logr.Logger, podName string, aeroCluster *asdbv1.AerospikeCluster) (*asdbv1.Rack, error) {
	rackID, rackRevision, err := utils.GetRackIDAndRevisionFromPodName(aeroCluster.Name, podName)
	if err != nil {
		return nil, err
	}

	logger.Info("Looking for rack in rackConfig", "rack-id", rackID, "rack-revision", rackRevision)

	racks := aeroCluster.Spec.RackConfig.Racks
	for idx := range racks {
		rack := &racks[idx]
		if rack.ID == rackID && rack.Revision == rackRevision {
			return rack, nil
		}
	}

	logger.Info("Rack not found in spec, checking in status", "rack-id", rackID, "rack-revision",
		rackRevision)

	// If not found in spec, check in status. This will be case when rackRevision is changed and old rack pod got
	// restarted somehow
	racks = aeroCluster.Status.RackConfig.Racks
	for idx := range racks {
		rack := &racks[idx]
		if rack.ID == rackID && rack.Revision == rackRevision {
			return rack, nil
		}
	}

	return nil, fmt.Errorf("rack with rack-id %d not found", rackID)
}

func (initp *InitParams) makeWorkDir() error {
	// defaultWorkDirectory already has the required dirs
	// if initp.workDir == defaultWorkDirectory then
	// it means that user has not provided any workDir in storage.volumes spec.
	defaultWorkDirectory := "/opt/aerospike"
	if initp.workDir != "" && initp.workDir != defaultWorkDirectory {
		defaultWorkDir := filepath.Join("workdir", "filesystem-volumes", initp.workDir)

		requiredDirs := [2]string{"smd", "usr/udf/lua"}
		for _, d := range requiredDirs {
			toCreate := filepath.Join(defaultWorkDir, d)
			initp.logger.Info("Creating directory", "dir", toCreate)

			if err := os.MkdirAll(toCreate, 0755); err != nil { //nolint:gocritic // file permission
				return err
			}
		}
	}

	return nil
}

func (initp *InitParams) setIPAndPorts(ctx context.Context) (err error) {
	netInfo := initp.networkInfo

	// Sets up port related variables.
	// Use NodePorts when a per-pod Service exists: multiPodPerHost, or networkLoadBalancer
	// (which creates that Service even when multiPodPerHost is false).
	if initp.isNodeNetwork() && (asdbv1.GetBool(initp.aeroCluster.Spec.PodSpec.MultiPodPerHost) ||
		initp.networkInfo.networkPolicy.UsesNetworkLoadBalancer()) {
		if netInfo.mappedServicePort, netInfo.mappedServiceTLSPort, netInfo.mappedAdminPort,
			netInfo.mappedAdminTLSPort, err = getPorts(
			ctx, initp.k8sClient, initp.aeroCluster.Namespace, initp.podName); err != nil {
			return err
		}
	} else {
		// Use the actual ports.
		netInfo.mappedServicePort = netInfo.servicePort
		netInfo.mappedServiceTLSPort = netInfo.serviceTLSPort
		netInfo.mappedAdminPort = netInfo.adminPort
		netInfo.mappedAdminTLSPort = netInfo.adminTLSPort
	}

	netInfo.loadBalancerServicePort = netInfo.mappedServicePort
	netInfo.loadBalancerServiceTLSPort = netInfo.mappedServiceTLSPort

	// With host networking the server listens on the node itself, so the host access types
	// use the actual ports. networkLoadBalancer keeps the NodePorts.
	if netInfo.hostNetwork {
		netInfo.mappedServicePort = netInfo.servicePort
		netInfo.mappedServiceTLSPort = netInfo.serviceTLSPort
		netInfo.mappedAdminPort = netInfo.adminPort
		netInfo.mappedAdminTLSPort = netInfo.adminTLSPort
	}

	if initp.isNodeNetwork() {
		if netInfo.internalIPs, netInfo.externalIPs, netInfo.configureAccessIP,
			netInfo.configuredAlterAccessIP, err = getHostIPS(
			ctx, initp.k8sClient, netInfo.hostIPs[0], netInfo.advertiseIPv6,
		); err != nil {
			return err
		}
	}

	pod := &corev1.Pod{}

	err = initp.k8sClient.Get(ctx, types.NamespacedName{
		Name:      initp.podName,
		Namespace: initp.namespace,
	}, pod)
	if err != nil {
		return err
	}

	if netInfo.podIPs, err = resolvePodIPs(
		os.Getenv(podIPsEnvVar), pod.Status.PodIPs, netInfo.podIPs[0], netInfo.advertiseIPv6,
	); err != nil {
		return err
	}

	initp.logger.Info("Gathering custom Interface related info if given")

	// populate custom interface IPs in case of customInterface network type
	if netInfo.customAccessNetworkIPs, err = parseCustomNetworkIP(netInfo.networkPolicy.AccessType, pod.Annotations,
		netInfo.networkPolicy.CustomAccessNetworkNames); err != nil {
		return err
	}

	if netInfo.customTLSAccessNetworkIPs, err = parseCustomNetworkIP(netInfo.networkPolicy.TLSAccessType, pod.Annotations,
		netInfo.networkPolicy.CustomTLSAccessNetworkNames); err != nil {
		return err
	}

	if netInfo.customAlternateAccessNetworkIPs, err = parseCustomNetworkIP(netInfo.networkPolicy.AlternateAccessType,
		pod.Annotations, netInfo.networkPolicy.CustomAlternateAccessNetworkNames); err != nil {
		return err
	}

	if netInfo.customTLSAlternateAccessNetworkIPs, err = parseCustomNetworkIP(netInfo.networkPolicy.TLSAlternateAccessType,
		pod.Annotations, netInfo.networkPolicy.CustomTLSAlternateAccessNetworkNames); err != nil {
		return err
	}

	if netInfo.customFabricNetworkIPs, err = parseCustomNetworkIP(netInfo.networkPolicy.FabricType, pod.Annotations,
		netInfo.networkPolicy.CustomFabricNetworkNames); err != nil {
		return err
	}

	if netInfo.customTLSFabricNetworkIPs, err = parseCustomNetworkIP(netInfo.networkPolicy.TLSFabricType, pod.Annotations,
		netInfo.networkPolicy.CustomTLSFabricNetworkNames); err != nil {
		return err
	}

	initp.logger.Info("Gathered custom Interface related info")

	return nil
}

// resolvePodIPs returns the pod's IPs, primary family first.
// It prefers envPodIPs (MY_POD_IPS). A pod created by an operator that does not set it falls
// back to the pod status, which kubelet may not have published yet on the pod's first start.
func resolvePodIPs(
	envPodIPs string, statusPodIPs []corev1.PodIP, primaryPodIP string, advertiseIPv6 bool,
) ([]string, error) {
	var podIPs []string

	for _, ip := range strings.Split(envPodIPs, ",") {
		if ip = strings.TrimSpace(ip); ip != "" {
			podIPs = append(podIPs, ip)
		}
	}

	if len(podIPs) > 0 {
		return podIPs, nil
	}

	for idx := range statusPodIPs {
		podIPs = append(podIPs, statusPodIPs[idx].IP)
	}

	if len(podIPs) > 0 {
		return podIPs, nil
	}

	if advertiseIPv6 {
		// Failing reruns the init container, by when the status is published.
		return nil, fmt.Errorf("pod IPs not available yet: %s is not set and status.podIPs is empty",
			podIPsEnvVar)
	}

	return []string{primaryPodIP}, nil
}

// Get tls, info port
func getPorts(ctx context.Context, k8sClient client.Client, namespace,
	podName string) (servicePort, serviceTLSPort, adminPort, adminTLSPort int32, err error) {
	serviceList := &corev1.ServiceList{}
	listOps := &client.ListOptions{Namespace: namespace}

	err = k8sClient.List(ctx, serviceList, listOps)
	if err != nil {
		return servicePort, serviceTLSPort, adminPort, adminTLSPort, err
	}

	for idx := range serviceList.Items {
		service := &serviceList.Items[idx]
		if service.Name == podName {
			for _, port := range service.Spec.Ports {
				switch port.Name {
				case "service":
					servicePort = port.NodePort
				case "tls-service":
					serviceTLSPort = port.NodePort
				case "admin":
					adminPort = port.NodePort
				case "tls-admin":
					adminTLSPort = port.NodePort
				}
			}

			break
		}
	}

	return servicePort, serviceTLSPort, adminPort, adminTLSPort, err
}

func (initp *InitParams) isNodeNetwork() bool {
	networkSet := sets.NewString(
		string(asdbv1.AerospikeNetworkTypePod),
		string(asdbv1.AerospikeNetworkTypeCustomInterface),
		string(initp.aeroCluster.Spec.AerospikeNetworkPolicy.AccessType),
		string(initp.aeroCluster.Spec.AerospikeNetworkPolicy.TLSAccessType),
		string(initp.aeroCluster.Spec.AerospikeNetworkPolicy.AlternateAccessType),
		string(initp.aeroCluster.Spec.AerospikeNetworkPolicy.TLSAlternateAccessType),
	)

	// If len of set is more than 2, it means network type different from "pod" and  "customInterface" are present.
	return networkSet.Len() > 2
}

// firstIP returns the primary entry of a primary-first IP list, or "" if it is empty.
func firstIP(ips []string) string {
	if len(ips) == 0 {
		return ""
	}

	return ips[0]
}

// isIPv6 reports whether addr is an IPv6 address literal. DNS names are not.
func isIPv6(addr string) bool {
	ip := net.ParseIP(addr)
	return ip != nil && ip.To4() == nil
}

// familyIPs holds at most one address per IP family.
type familyIPs struct {
	v4, v6 string
}

func (f *familyIPs) set(addr string) {
	switch {
	case net.ParseIP(addr) == nil:
		return
	case isIPv6(addr):
		f.v6 = addr
	default:
		f.v4 = addr
	}
}

func (f *familyIPs) get(ipv4 bool) string {
	if ipv4 {
		return f.v4
	}

	return f.v6
}

// ordered returns the set addresses with the given primary family first.
func (f *familyIPs) ordered(primaryIPv4 bool) []string {
	ips := make([]string, 0, 2)

	for _, ipv4 := range []bool{primaryIPv4, !primaryIPv4} {
		if ip := f.get(ipv4); ip != "" {
			ips = append(ips, ip)
		}
	}

	return ips
}

// getHostIPS returns the node's internal and external IPs, at most one per family, with hostIP's
// family first. A missing primary-family internal IP falls back to hostIP, as before.
// Internal IPs stand in for external ones only when the node has no external IP that can be
// advertised: IPv4, or IPv6 with advertiseIPv6. Otherwise only the real external IPs are returned,
// so an external client is not handed an internal address next to a reachable one.
// Note: the IPs returned from here should match the IPs used in the node summary.
func getHostIPS(ctx context.Context, k8sClient client.Client, hostIP string, advertiseIPv6 bool) (
	internalIPs, externalIPs []string, configuredAccessIP, configuredAlternateAccessIP string, err error) {
	internalIPs = []string{hostIP}
	externalIPs = []string{hostIP}
	nodeList := &corev1.NodeList{}

	if err := k8sClient.List(ctx, nodeList); err != nil {
		return internalIPs, externalIPs, configuredAccessIP, configuredAlternateAccessIP, err
	}

	primaryIPv4 := !isIPv6(hostIP)

	for idx := range nodeList.Items {
		node := &nodeList.Items[idx]
		matchFound := false

		var nodeInternalIPs, nodeExternalIPs familyIPs

		// Per-family last-wins, as before, so the IPv4 pick is unchanged.
		for _, add := range node.Status.Addresses {
			if add.Address == hostIP {
				matchFound = true
			}

			switch add.Type { //nolint:exhaustive // other address types are hostnames
			case corev1.NodeInternalIP:
				nodeInternalIPs.set(add.Address)
			case corev1.NodeExternalIP:
				nodeExternalIPs.set(add.Address)
			}
		}

		if matchFound {
			if nodeInternalIPs.get(primaryIPv4) == "" {
				nodeInternalIPs.set(hostIP)
			}

			// An IPv6 external IP is dropped later without advertise-ipv6, so it does not count.
			hasExternalIP := nodeExternalIPs.v4 != "" || (advertiseIPv6 && nodeExternalIPs.v6 != "")

			if !hasExternalIP {
				if nodeExternalIPs.get(primaryIPv4) == "" {
					nodeExternalIPs.set(hostIP)
				}

				if nodeExternalIPs.get(!primaryIPv4) == "" {
					nodeExternalIPs.set(nodeInternalIPs.get(!primaryIPv4))
				}
			}

			internalIPs = nodeInternalIPs.ordered(primaryIPv4)
			externalIPs = nodeExternalIPs.ordered(primaryIPv4)

			if ip, exists := node.Labels[configuredAccessIPLabel]; exists {
				configuredAccessIP = ip
			}

			if ip, exists := node.Labels[configuredAlternateAccessIPLabel]; exists {
				configuredAlternateAccessIP = ip
			}

			break
		}
	}

	return internalIPs, externalIPs, configuredAccessIP, configuredAlternateAccessIP, nil
}

// parseCustomNetworkIP function parses the network IPs for the given list of network names
// It parses network status info from pod annotations key `k8s.v1.cni.cncf.io/network-status` which is added by CNI
func parseCustomNetworkIP(networkType asdbv1.AerospikeNetworkType,
	annotations map[string]string, networks []string,
) ([]string, error) {
	if networkType != asdbv1.AerospikeNetworkTypeCustomInterface {
		return nil, nil
	}

	if _, exists := annotations[networkStatusAnnotation]; !exists {
		return nil, fmt.Errorf("required pod network status annotation key %s is missing", networkStatusAnnotation)
	}

	var (
		networkIPs  []string
		netStatuses []netattach.NetworkStatus
	)

	if err := json.Unmarshal([]byte(annotations[networkStatusAnnotation]), &netStatuses); err != nil {
		return nil, fmt.Errorf("%s json unmarshal failed, error: %s", networkStatusAnnotation, err.Error())
	}

	networkSet := sets.NewString(networks...)

	for idx := range netStatuses {
		network := &netStatuses[idx]
		if networkSet.Has(network.Name) {
			if len(network.IPs) == 0 {
				return networkIPs, fmt.Errorf("ips list empty for network %s in pod annotations key %s",
					network.Name, networkStatusAnnotation)
			}

			networkIPs = append(networkIPs, network.IPs...)
		}
	}

	if len(networkIPs) == 0 {
		return networkIPs, fmt.Errorf("networks %+v not found in pod annotations key %s",
			networks, networkStatusAnnotation)
	}

	return networkIPs, nil
}
