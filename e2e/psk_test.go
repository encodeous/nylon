//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"net/netip"
	"testing"
	"time"

	"github.com/encodeous/nylon/state"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/testcontainers/testcontainers-go"
)

func TestPresharedKey(t *testing.T) {
	t.Parallel()
	h := NewHarness(t)
	ctx := context.Background()

	node1Key, node2Key, node3Key, clientKey := state.GenerateKey(), state.GenerateKey(), state.GenerateKey(), state.GenerateKey()
	node1IP, node2IP, node3IP, clientIP := GetIP(h.Subnet, 10), GetIP(h.Subnet, 11), GetIP(h.Subnet, 12), GetIP(h.Subnet, 13)
	psk := state.GeneratePresharedKey()
	otherPSK := state.GeneratePresharedKey()

	configDir := h.SetupTestDir()
	central := state.CentralCfg{
		Routers: []state.RouterCfg{
			SimpleRouter("node1", node1Key.Pubkey(), "10.0.0.1", ""),
			SimpleRouter("node2", node2Key.Pubkey(), "10.0.0.2", node2IP),
			SimpleRouter("node3", node3Key.Pubkey(), "10.0.0.3", node3IP),
		},
		Clients: []state.ClientCfg{{NodeCfg: state.NodeCfg{
			Id:        "client",
			PubKey:    clientKey.Pubkey(),
			Addresses: []netip.Addr{netip.MustParseAddr("10.0.0.4")},
		}}},
		Graph: []string{
			"node1, node2",
			"node2, node3",
			"node2, client",
		},
		Timestamp:    time.Now().UnixNano(),
		PresharedKey: &psk,
	}
	centralPath := h.WriteConfig(configDir, "central.yaml", central)
	// node3 has the same network but a different key, so it should never link with node2.
	mismatched := central
	mismatched.PresharedKey = &otherPSK
	mismatchedPath := h.WriteConfig(configDir, "central-mismatched.yaml", mismatched)

	h.StartNodes(
		NodeSpec{Name: "node1", IP: node1IP, CentralConfigPath: centralPath, NodeConfigPath: h.WriteConfig(configDir, "node1.yaml", SimpleLocal("node1", node1Key))},
		NodeSpec{Name: "node2", IP: node2IP, CentralConfigPath: centralPath, NodeConfigPath: h.WriteConfig(configDir, "node2.yaml", SimpleLocal("node2", node2Key))},
		NodeSpec{Name: "node3", IP: node3IP, CentralConfigPath: mismatchedPath, NodeConfigPath: h.WriteConfig(configDir, "node3.yaml", SimpleLocal("node3", node3Key))},
	)

	ping := func(from, to string) bool {
		_, _, err := h.Exec(from, []string{"ping", "-c", "1", "-W", "1", to})
		return err == nil
	}
	requireReachable := func(from, to string) {
		t.Helper()
		deadline := time.Now().Add(30 * time.Second)
		for !ping(from, to) {
			if time.Now().After(deadline) {
				for _, n := range []string{"node1", "node2", "node3"} {
					h.PrintLogs(n)
				}
				t.Fatalf("%s cannot reach %s", from, to)
			}
			time.Sleep(time.Second)
		}
	}
	requireUnreachable := func(from, to string) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if ping(from, to) {
				t.Fatalf("%s reached %s across mismatched preshared keys", from, to)
			}
			time.Sleep(time.Second)
		}
	}

	t.Log("nodes with the same preshared key link up")
	requireReachable("node1", "10.0.0.2")

	t.Log("a node with a different preshared key cannot link")
	requireUnreachable("node2", "10.0.0.3")

	clientContainer, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image:          ImageName,
			Networks:       []string{h.Network.Name},
			NetworkAliases: map[string][]string{h.Network.Name: {"client"}},
			Entrypoint:     []string{"/bin/sh", "-c", "sleep infinity"},
			HostConfigModifier: func(hostConfig *container.HostConfig) {
				hostConfig.Privileged = true
				hostConfig.CapAdd = []string{"NET_ADMIN"}
			},
			EndpointSettingsModifier: func(m map[string]*network.EndpointSettings) {
				if s, ok := m[h.Network.Name]; ok {
					s.IPAMConfig = &network.EndpointIPAMConfig{IPv4Address: netip.MustParseAddr(clientIP)}
				}
			},
		},
		Started: true,
	})
	if err != nil {
		t.Fatalf("failed to start client container: %v", err)
	}
	h.mu.Lock()
	h.Nodes["client"] = clientContainer
	h.mu.Unlock()
	t.Cleanup(func() { clientContainer.Terminate(ctx) })

	execClient := func(cmd string) {
		t.Helper()
		if _, _, err := h.Exec("client", []string{"/bin/sh", "-c", cmd}); err != nil {
			t.Fatalf("client exec %q failed: %v", cmd, err)
		}
	}
	privText, _ := clientKey.MarshalText()
	node2Pub, _ := node2Key.Pubkey().MarshalText()
	pskText, _ := psk.MarshalText()
	otherText, _ := otherPSK.MarshalText()
	setClientPSK := func(key []byte) {
		t.Helper()
		execClient(fmt.Sprintf("echo %s > /tmp/psk && wg set wg0 peer %s preshared-key /tmp/psk && rm /tmp/psk", key, node2Pub))
	}

	execClient("ip link add dev wg0 type wireguard")
	execClient("ip address add dev wg0 10.0.0.4/32")
	execClient(fmt.Sprintf("echo %s > /tmp/wg_priv && wg set wg0 private-key /tmp/wg_priv && rm /tmp/wg_priv", privText))
	execClient("ip link set up dev wg0")
	execClient(fmt.Sprintf("wg set wg0 peer %s endpoint %s:57175 allowed-ips 10.0.0.0/24 persistent-keepalive 5", node2Pub, node2IP))
	execClient("ip route add 10.0.0.0/24 dev wg0")
	setClientPSK(otherText)

	t.Log("a stock WireGuard client with the wrong preshared key cannot connect")
	requireUnreachable("client", "10.0.0.1")

	t.Log("the same client connects once it uses the network's preshared key")
	setClientPSK(pskText)
	requireReachable("client", "10.0.0.1")
}
