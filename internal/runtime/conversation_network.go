package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"sort"
	"strings"
	"time"
)

// Daemons using docker.sock listen in their own network namespace. Join
// native workspaces to that same network and advertise its reachable IP.
func conversationDockerAccess(ctx context.Context) (string, string, error) {
	host := strings.TrimSpace(os.Getenv("AGENTFLOW_CONVERSATION_RELAY_HOST"))
	network := strings.TrimSpace(os.Getenv("AGENTFLOW_CONVERSATION_DOCKER_NETWORK"))
	if strings.ContainsAny(host, "/\\\r\n\x00") || strings.ContainsAny(network, "\r\n\x00") {
		return "", "", fmt.Errorf("invalid conversation network configuration")
	}
	if host != "" && network != "" {
		return host, network, nil
	}
	if !conversationPlatformInContainer() {
		if host == "" {
			host = "host.docker.internal"
			// A rootless daemon runs containers inside RootlessKit's own network
			// namespace, where host-gateway names that namespace rather than
			// this host, so relays bound here are unreachable through it.
			// Outbound traffic from that namespace still reaches the host's
			// own addresses (slirp4netns and pasta alike), so advertise the
			// address of the default route instead.
			if dockerDaemonRootless(ctx) {
				ip, err := rootlessRelayIPv4(conversationDefaultRouteIPv4())
				if err != nil {
					return "", "", err
				}
				host = ip
			}
		}
		return host, network, nil
	}
	addresses := map[string]bool{}
	interfaces, err := net.Interfaces()
	if err != nil {
		return "", "", err
	}
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		items, _ := iface.Addrs()
		for _, item := range items {
			ip, _, err := net.ParseCIDR(item.String())
			if err == nil && ip.To4() != nil && ip.IsGlobalUnicast() {
				addresses[ip.String()] = true
			}
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	inspect := func(ids []string) (string, string) {
		args := append([]string{"inspect", "--format", "{{json .NetworkSettings.Networks}}"}, ids...)
		data, err := exec.CommandContext(ctx, "docker", args...).Output()
		if err != nil {
			return "", ""
		}
		return matchConversationNetwork(string(data), addresses, network)
	}
	hostname, _ := os.Hostname()
	ip, selected := inspect([]string{hostname})
	if ip == "" {
		ids, err := exec.CommandContext(ctx, "docker", "ps", "-q").Output()
		if err == nil && len(strings.Fields(string(ids))) > 0 {
			ip, selected = inspect(strings.Fields(string(ids)))
		}
	}
	if ip == "" {
		return "", "", fmt.Errorf("Cannot determine a container network reachable from the workspace; set AGENTFLOW_CONVERSATION_RELAY_HOST and AGENTFLOW_CONVERSATION_DOCKER_NETWORK")
	}
	if host == "" {
		host = ip
	}
	return host, selected, nil
}

func matchConversationNetwork(data string, addresses map[string]bool, requested string) (string, string) {
	for _, line := range strings.Split(data, "\n") {
		var networks map[string]struct{ IPAddress string }
		if json.Unmarshal([]byte(line), &networks) != nil {
			continue
		}
		names := make([]string, 0, len(networks))
		for name := range networks {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			if (requested == "" || requested == name) && addresses[networks[name].IPAddress] {
				return networks[name].IPAddress, name
			}
		}
	}
	return "", ""
}

// conversationPlatformInContainer reports whether this process itself runs in
// a container (Docker, Podman or Kubernetes). Tests may replace it.
var conversationPlatformInContainer = func() bool {
	_, dockerErr := os.Stat("/.dockerenv")
	_, podmanErr := os.Stat("/run/.containerenv")
	return dockerErr == nil || podmanErr == nil || os.Getenv("KUBERNETES_SERVICE_HOST") != ""
}

// conversationDefaultRouteIPv4 finds the host address that rootless Docker
// workspaces use to reach relays bound on this host. Tests may replace it.
var conversationDefaultRouteIPv4 = defaultRouteIPv4

// defaultRouteIPv4 asks the kernel which local IPv4 address it would use for
// the default route. Connecting a UDP socket only selects a route; no packet
// is sent. The target is a TEST-NET-1 documentation address.
func defaultRouteIPv4() net.IP {
	conn, err := net.Dial("udp4", "192.0.2.1:9")
	if err != nil {
		return nil
	}
	defer conn.Close()
	if addr, ok := conn.LocalAddr().(*net.UDPAddr); ok {
		return addr.IP
	}
	return nil
}

func rootlessRelayIPv4(ip net.IP) (string, error) {
	if ip4 := ip.To4(); ip4 != nil && ip4.IsGlobalUnicast() {
		return ip4.String(), nil
	}
	return "", fmt.Errorf("rootless Docker cannot reach this host through host.docker.internal and no IPv4 default route address was found; set AGENTFLOW_CONVERSATION_RELAY_HOST to a host address reachable from workspace containers")
}
