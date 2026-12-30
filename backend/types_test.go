package backend

import (
	"net/netip"
	"slices"
	"testing"

	"github.com/moby/moby/api/types/network"
)

func TestDockerPortAndDNSConfig(t *testing.T) {
	backend := BackendConfig{
		ContainerName: "fixture",
		Expose:        []string{"8080-8081", "8053/UDP"},
		DNS:           []string{"192.0.2.10", "2001:db8::10"},
	}

	config, err := backend.ToContainerConfig()
	if err != nil {
		t.Fatal(err)
	}
	host, err := backend.ToHostConfig(true)
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"8080/tcp", "8081/tcp", "8053/udp"} {
		port := network.MustParsePort(value)
		if _, ok := config.ExposedPorts[port]; !ok {
			t.Errorf("%s is missing from exposed ports", value)
		}
		bindings := host.PortBindings[port]
		if len(bindings) != 1 || bindings[0].HostIP != netip.MustParseAddr("127.0.0.1") || bindings[0].HostPort != "" {
			t.Errorf("%s is not bound to an ephemeral loopback port: %v", value, bindings)
		}
	}
	if len(config.ExposedPorts) != 3 || len(host.PortBindings) != 3 {
		t.Fatal("unexpected additional ports")
	}
	if got := backend.GetFirstExposedPort(); got != "8080" {
		t.Errorf("first port = %s, want 8080", got)
	}
	if !slices.Equal(host.DNS, []netip.Addr{netip.MustParseAddr("192.0.2.10"), netip.MustParseAddr("2001:db8::10")}) {
		t.Errorf("unexpected DNS addresses: %v", host.DNS)
	}
	unpublished, err := backend.ToHostConfig(false)
	if err != nil || len(unpublished.PortBindings) != 0 {
		t.Fatalf("unexpected published ports or error: %v, %v", unpublished, err)
	}
}

func TestDockerConfigRejectsInvalidAddresses(t *testing.T) {
	if _, err := (&BackendConfig{Expose: []string{"not-a-port"}}).ToContainerConfig(); err == nil {
		t.Error("invalid exposed port accepted")
	}
	if _, err := (&BackendConfig{DNS: []string{"not-an-ip"}}).ToHostConfig(false); err == nil {
		t.Error("invalid DNS address accepted")
	}
}

func TestPublishedHostPortRequiresExactPortNumber(t *testing.T) {
	ports := network.PortMap{
		network.MustParsePort("8000/tcp"): {{HostPort: "12300"}},
		network.MustParsePort("80/udp"):   {{HostPort: "12301"}},
	}
	if got := publishedHostPort(ports, "80"); got != "12301" {
		t.Errorf("found %q, want the matching UDP port 12301", got)
	}
	ports[network.MustParsePort("80/tcp")] = []network.PortBinding{{HostPort: "12302"}}
	if got := publishedHostPort(ports, "80"); got != "12302" {
		t.Errorf("found %q, want the preferred TCP port 12302", got)
	}
	if got := publishedHostPort(ports, "8"); got != "" {
		t.Errorf("found an unrelated port: %s", got)
	}
}
