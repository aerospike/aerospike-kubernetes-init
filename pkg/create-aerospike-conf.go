package pkg

import (
	"bufio"
	_ "embed"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"

	asdbv1 "github.com/aerospike/aerospike-kubernetes-operator/v4/api/v1"
)

//go:embed fips-confs/openssl.cnf
var opensslCnf []byte

//go:embed fips-confs/fips.cnf
var fipsCnf []byte

const (
	aerospikeTemplateConf = "/etc/aerospike/aerospike.template.conf"
	aerospikeConf         = "/etc/aerospike/aerospike.conf"
	peers                 = "/etc/aerospike/peers"
	aerospikeOpensslCnf   = "/etc/aerospike/openssl.cnf"
	aerospikeFipsCnf      = "/etc/aerospike/fips.cnf"
	access                = "access"
	alternateAccess       = "alternate-access"
	tlsAccess             = "tls-access"
	tlsAlternateAccess    = "tls-alternate-access"
	address               = "address"
	tlsAddress            = "tls-address"
)

func (initp *InitParams) createAerospikeConf() error {
	if err := initp.checkPrimaryFamily(); err != nil {
		return err
	}

	data, err := os.ReadFile(aerospikeTemplateConf)
	if err != nil {
		return err
	}

	confString := string(data)

	// Update node ids in configuration file
	confString = strings.ReplaceAll(confString, "ENV_NODE_ID", initp.nodeID)

	if initp.networkInfo.servicePort != 0 {
		if confString, err = initp.substituteEndpoint(
			initp.networkInfo.networkPolicy.AccessType, access, initp.networkInfo.configureAccessIP,
			"", initp.networkInfo.customAccessNetworkIPs, confString); err != nil {
			return err
		}

		if confString, err = initp.substituteEndpoint(
			initp.networkInfo.networkPolicy.AlternateAccessType, alternateAccess, initp.networkInfo.configuredAlterAccessIP,
			initp.networkInfo.loadBalancerAlternateAccessAddress, initp.networkInfo.customAlternateAccessNetworkIPs,
			confString); err != nil {
			return err
		}
	}

	if initp.networkInfo.serviceTLSPort != 0 {
		if confString, err = initp.substituteEndpoint(
			initp.networkInfo.networkPolicy.TLSAccessType, tlsAccess, initp.networkInfo.configureAccessIP,
			"", initp.networkInfo.customTLSAccessNetworkIPs, confString); err != nil {
			return err
		}

		if confString, err = initp.substituteEndpoint(
			initp.networkInfo.networkPolicy.TLSAlternateAccessType, tlsAlternateAccess,
			initp.networkInfo.configuredAlterAccessIP, initp.networkInfo.loadBalancerTLSAlternateAccessAddress,
			initp.networkInfo.customTLSAlternateAccessNetworkIPs,
			confString); err != nil {
			return err
		}
	}

	if initp.networkInfo.fabricPort != 0 &&
		initp.networkInfo.networkPolicy.FabricType == asdbv1.AerospikeNetworkTypeCustomInterface {
		var fabricIPs []string

		if fabricIPs, err = initp.advertisableIPs(asdbv1.ConfKeyNetworkFabric,
			initp.networkInfo.customFabricNetworkIPs); err != nil {
			return err
		}

		confString = insertAddresses(confString, asdbv1.ConfKeyNetworkFabric, address, fabricIPs)
	}

	if initp.networkInfo.fabricTLSPort != 0 &&
		initp.networkInfo.networkPolicy.TLSFabricType == asdbv1.AerospikeNetworkTypeCustomInterface {
		var fabricIPs []string

		if fabricIPs, err = initp.advertisableIPs(asdbv1.ConfKeyNetworkFabric,
			initp.networkInfo.customTLSFabricNetworkIPs); err != nil {
			return err
		}

		confString = insertAddresses(confString, asdbv1.ConfKeyNetworkFabric, tlsAddress, fabricIPs)
	}

	readFile, err := os.Open(peers)
	if err != nil {
		return err
	}

	defer readFile.Close()

	fileScanner := bufio.NewScanner(readFile)

	// Update mesh seeds in the configuration file
	for fileScanner.Scan() {
		peer := fileScanner.Text()
		if strings.Contains(peer, initp.podName) {
			continue
		}

		if initp.networkInfo.heartBeatPort != 0 {
			confString = strings.ReplaceAll(confString, "heartbeat {",
				fmt.Sprintf("heartbeat {\n        mesh-seed-address-port %s %d", peer, initp.networkInfo.heartBeatPort))
		}

		if initp.networkInfo.heartBeatTLSPort != 0 {
			confString = strings.ReplaceAll(confString, "heartbeat {",
				fmt.Sprintf("heartbeat {\n        tls-mesh-seed-address-port %s %d", peer, initp.networkInfo.heartBeatTLSPort))
		}
	}

	// If host networking is used force heartbeat and fabric to advertise network
	// interface bound to K8s node's host network.
	if initp.networkInfo.hostNetwork {
		// With host networking the pod IPs are the node's IPs.
		var hostIPs []string

		if hostIPs, err = initp.advertisableIPs(asdbv1.ConfKeyNetworkHeartbeat+"/"+asdbv1.ConfKeyNetworkFabric,
			initp.networkInfo.podIPs); err != nil {
			return err
		}

		if initp.networkInfo.heartBeatPort != 0 {
			confString = insertAddresses(confString, asdbv1.ConfKeyNetworkHeartbeat, address, hostIPs)
		}

		if initp.networkInfo.heartBeatTLSPort != 0 {
			confString = insertAddresses(confString, asdbv1.ConfKeyNetworkHeartbeat, tlsAddress, hostIPs)
		}

		if initp.networkInfo.fabricPort != 0 {
			confString = insertAddresses(confString, asdbv1.ConfKeyNetworkFabric, address, hostIPs)
		}

		if initp.networkInfo.fabricTLSPort != 0 {
			confString = insertAddresses(confString, asdbv1.ConfKeyNetworkFabric, tlsAddress, hostIPs)
		}
	}

	// Update namespace sections with rack-id from pod annotation
	confString = initp.updateNamespaceRackID(confString)

	// Remove escape sequence from LDAP configuration if any
	confString = strings.ReplaceAll(confString, "$${_DNE}{un}", "${un}")
	confString = strings.ReplaceAll(confString, "$${_DNE}{dn}", "${dn}")

	if err = os.WriteFile(aerospikeConf, []byte(confString), 0644); err != nil { //nolint:gocritic,gosec // file permission
		return err
	}

	if err := os.Remove(aerospikeTemplateConf); err != nil {
		return err
	}

	initp.logger.Info(fmt.Sprintf("Final aerospike conf file %s: \n%s", aerospikeConf, confString))

	return nil
}

func (initp *InitParams) createAerospikeOpensslAndFipsCnf() error {
	initp.logger.Info("Creating openssl.cnf and fips.cnf files")
	//nolint:gocritic,gosec // file permission
	if err := os.WriteFile(aerospikeOpensslCnf, opensslCnf, 0644); err != nil {
		return fmt.Errorf("failed to write openssl.cnf: %v", err)
	}

	//nolint:gocritic,gosec // file permission
	if err := os.WriteFile(aerospikeFipsCnf, fipsCnf, 0644); err != nil {
		return fmt.Errorf("failed to write fips.cnf: %v", err)
	}

	initp.logger.Info("Successfully created openssl.cnf and fips.cnf files")

	return nil
}

// updateNamespaceRackID replaces rack-id field in namespace sections
// using the value from pod annotation "aerospike.com/override-rack-id"
// Only proceeds if EnableRackIDOverride is set to true in AerospikeCluster CR spec
// Only replaces rack-id if it exists in the template, does not add if missing
func (initp *InitParams) updateNamespaceRackID(confString string) string {
	// Check if dynamic rack-id is enabled in AerospikeCluster CR spec
	if !asdbv1.GetBool(initp.aeroCluster.Spec.EnableRackIDOverride) {
		initp.logger.Info("EnableRackIDOverride not set, skipping rack-id update")
		return confString
	}

	initp.logger.Info("Updating namespace sections with override rack-id", "rack-id", initp.overrideRackID)

	// Use regex to replace all rack-id values with the annotation value
	rackIDPattern := regexp.MustCompile(`rack-id\s+\d+`)
	result := rackIDPattern.ReplaceAllString(confString, fmt.Sprintf("rack-id    %d", initp.overrideRackID))

	return result
}

// checkPrimaryFamily rejects an IPv6-primary pod without advertise-ipv6: the server would drop every
// IPv6 address, including the heartbeat seeds, so the cluster could never form.
func (initp *InitParams) checkPrimaryFamily() error {
	podIP := firstIP(initp.networkInfo.podIPs)
	if isIPv6(podIP) && !initp.networkInfo.advertiseIPv6 {
		return fmt.Errorf("pod IP %s is IPv6, the cluster's primary IP family: set advertise-ipv6 true in "+
			"aerospikeConfig.service", podIP)
	}

	return nil
}

// insertAddresses adds one "<key> <ip>" line per IP, in order, at the top of every "<stanza> {" block.
func insertAddresses(confString, stanza, key string, ips []string) string {
	var lines strings.Builder

	// 8 spaces, fixed in config writer file config manager lib
	// TODO: The search pattern is not robust. Add a better marker in management lib.
	for _, ip := range ips {
		fmt.Fprintf(&lines, "\n        %s %s", key, ip)
	}

	return strings.ReplaceAll(confString, stanza+" {", stanza+" {"+lines.String())
}

// advertisableIPs drops IPv6 addresses unless advertise-ipv6 is set, since the server would discard
// them anyway, and keeps the order because clients try addresses in order. It errors when that
// leaves nothing: the server would otherwise start unable to form a cluster, with no hint why.
func (initp *InitParams) advertisableIPs(use string, ips []string) ([]string, error) {
	if initp.networkInfo.advertiseIPv6 {
		return ips, nil
	}

	filtered := make([]string, 0, len(ips))

	for _, ip := range ips {
		if !isIPv6(ip) {
			filtered = append(filtered, ip)
		}
	}

	if len(filtered) == 0 && len(ips) != 0 {
		return nil, fmt.Errorf("no IPv4 address available for %s (found %v): set advertise-ipv6 true in "+
			"aerospikeConfig.service to use IPv6", use, ips)
	}

	return filtered, nil
}

// Update access addresses in the configuration file
// Compute the access endpoints based on network policy.
// As a kludge the computed values are stored late to update node summary.
func (initp *InitParams) substituteEndpoint(networkType asdbv1.AerospikeNetworkType,
	addressType, configuredIP, loadBalancerAddress string, interfaceIPs []string, confString string) (string, error) {
	var (
		accessAddresses []string
		accessPort      int32
	)

	servicePort := initp.networkInfo.servicePort
	mappedServicePort := initp.networkInfo.mappedServicePort
	loadBalancerServicePort := initp.networkInfo.loadBalancerServicePort

	if addressType == tlsAccess || addressType == tlsAlternateAccess {
		servicePort = initp.networkInfo.serviceTLSPort
		mappedServicePort = initp.networkInfo.mappedServiceTLSPort
		loadBalancerServicePort = initp.networkInfo.loadBalancerServiceTLSPort
	}

	//nolint:exhaustive // fallback to default
	switch networkType {
	case asdbv1.AerospikeNetworkTypePod:
		accessAddresses = initp.networkInfo.podIPs
		accessPort = servicePort

	case asdbv1.AerospikeNetworkTypeHostInternal:
		accessAddresses = initp.networkInfo.internalIPs
		accessPort = mappedServicePort

	case asdbv1.AerospikeNetworkTypeHostExternal:
		accessAddresses = initp.networkInfo.externalIPs
		accessPort = mappedServicePort

	case asdbv1.AerospikeNetworkTypeConfigured:
		if configuredIP == "" {
			return confString, fmt.Errorf("configuredIP missing: set %s and %s node labels to use NetworkPolicy "+
				"configuredIP for access and alternateAccess addresses",
				configuredAccessIPLabel, configuredAlternateAccessIPLabel)
		}

		accessAddresses = append(accessAddresses, configuredIP)
		accessPort = mappedServicePort

	case asdbv1.AerospikeNetworkTypeCustomInterface:
		accessAddresses = interfaceIPs
		accessPort = servicePort

	case asdbv1.AerospikeNetworkTypeNetworkLoadBalancer:
		accessAddresses = append(accessAddresses, loadBalancerAddress)
		accessPort = loadBalancerServicePort

	default:
		accessAddresses = initp.networkInfo.podIPs
		accessPort = servicePort
	}

	accessAddresses, err := initp.advertisableIPs(addressType+"-address", accessAddresses)
	if err != nil {
		return confString, err
	}

	// Store computed address to update the status later.
	switch addressType {
	case access:
		initp.networkInfo.globalAddressesAndPorts.globalAccessAddress = accessAddresses
		initp.networkInfo.globalAddressesAndPorts.globalAccessPort = accessPort

	case alternateAccess:
		initp.networkInfo.globalAddressesAndPorts.globalAlternateAccessAddress = accessAddresses
		initp.networkInfo.globalAddressesAndPorts.globalAlternateAccessPort = accessPort

	case tlsAccess:
		initp.networkInfo.globalAddressesAndPorts.globalTLSAccessAddress = accessAddresses
		initp.networkInfo.globalAddressesAndPorts.globalTLSAccessPort = accessPort

	case tlsAlternateAccess:
		initp.networkInfo.globalAddressesAndPorts.globalTLSAlternateAccessAddress = accessAddresses
		initp.networkInfo.globalAddressesAndPorts.globalTLSAlternateAccessPort = accessPort
	}

	// Substitute in the configuration file.
	// If multiple IPs are found, then add all of them in the specific addressType
	var newStr string
	for _, addr := range accessAddresses {
		newStr += fmt.Sprintf("%s-address    %s\n        ", addressType, addr)
	}

	confString = strings.ReplaceAll(confString, fmt.Sprintf("%s-address    <%s-address>", addressType, addressType),
		strings.TrimSuffix(newStr, "\n        "))

	re := regexp.MustCompile(fmt.Sprintf("\\s*%s-port\\s*%d", addressType, servicePort))

	if portString := re.FindString(confString); portString != "" {
		// # This port is set in api/v1beta1/aerospikecluster_mutating_webhook.go and is used as placeholder.
		confString = strings.ReplaceAll(confString, portString,
			strings.ReplaceAll(portString, strconv.Itoa(int(servicePort)), strconv.Itoa(int(accessPort))))
	}

	return confString, nil
}
