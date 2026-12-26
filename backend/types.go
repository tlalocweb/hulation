package backend

import (
	"fmt"
	"net/netip"
	"strconv"
	"strings"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
)

// RegistryConfig holds credentials for a private Docker registry.
type RegistryConfig struct {
	Server   string `yaml:"server"`
	Username string `yaml:"username"`
	Password string `yaml:"password"`
}

// BackendConfig represents a Docker container backend service that hulation
// reverse-proxies to. Config fields are compose-compatible where possible.
type BackendConfig struct {
	// Hulation-specific fields
	VirtualPath    string `yaml:"virtual_path"`             // URL path hulation serves, e.g. "/api"
	ContainerPath  string `yaml:"container_path,omitempty"` // Path on the container, e.g. "/api/v2"
	HealthCheckURL string `yaml:"health_check,omitempty"`   // Optional HTTP health endpoint to poll
	HealthTimeout  int    `yaml:"health_timeout,omitempty"` // Seconds to wait for healthy (default 30)
	// Per-backend override of the global backend_logs config. nil =
	// inherit global. When non-nil, fully replaces the global block.
	Logs *LogConfig `yaml:"logs,omitempty"`

	// Compose-compatible fields
	ContainerName string            `yaml:"container_name"`
	Image         string            `yaml:"image"`
	Expose        []string          `yaml:"expose,omitempty"`
	Restart       string            `yaml:"restart,omitempty"`
	Environment   []string          `yaml:"environment,omitempty"`
	Command       stringOrSlice     `yaml:"command,omitempty"`
	Volumes       []string          `yaml:"volumes,omitempty"`
	Ports         []string          `yaml:"ports,omitempty"`
	Labels        map[string]string `yaml:"labels,omitempty"`
	WorkingDir    string            `yaml:"working_dir,omitempty"`
	Entrypoint    stringOrSlice     `yaml:"entrypoint,omitempty"`
	User          string            `yaml:"user,omitempty"`
	NetworkMode   string            `yaml:"network_mode,omitempty"`
	ExtraHosts    []string          `yaml:"extra_hosts,omitempty"`
	DNS           []string          `yaml:"dns,omitempty"`
	CapAdd        []string          `yaml:"cap_add,omitempty"`
	CapDrop       []string          `yaml:"cap_drop,omitempty"`
	Privileged    bool              `yaml:"privileged,omitempty"`
	ReadOnly      bool              `yaml:"read_only,omitempty"`
	Tmpfs         []string          `yaml:"tmpfs,omitempty"`

	// Runtime fields (not from YAML)
	resolvedAddr string
	networkName  string
	containerID  string
	ready        bool
}

// stringOrSlice handles docker-compose's flexible command/entrypoint syntax:
// either a single string (shell form) or a list of strings (exec form).
type stringOrSlice []string

func (s *stringOrSlice) UnmarshalYAML(unmarshal func(interface{}) error) error {
	// Try string first
	var str string
	if err := unmarshal(&str); err == nil {
		*s = strings.Fields(str)
		return nil
	}
	// Try slice
	var slice []string
	if err := unmarshal(&slice); err != nil {
		return fmt.Errorf("command/entrypoint must be a string or list of strings: %w", err)
	}
	*s = slice
	return nil
}

// GetFirstExposedPort returns the first port from the expose list, or "80" as default.
func (b *BackendConfig) GetFirstExposedPort() string {
	if len(b.Expose) > 0 {
		if ports, err := network.ParsePortRange(b.Expose[0]); err == nil {
			return strconv.FormatUint(uint64(ports.Start()), 10)
		}
	}
	return "80"
}

// GetProxyTarget returns the resolved HTTP URL for this backend.
func (b *BackendConfig) GetProxyTarget() string {
	return "http://" + b.resolvedAddr
}

// GetResolvedAddr returns the resolved address (host:port) for this backend.
func (b *BackendConfig) GetResolvedAddr() string {
	return b.resolvedAddr
}

// SetResolvedAddr sets the address used to reach this backend.
func (b *BackendConfig) SetResolvedAddr(addr string) {
	b.resolvedAddr = addr
}

// GetContainerID returns the Docker container ID.
func (b *BackendConfig) GetContainerID() string {
	return b.containerID
}

// SetContainerID sets the Docker container ID.
func (b *BackendConfig) SetContainerID(id string) {
	b.containerID = id
}

// IsReady returns whether the backend has passed health checks.
func (b *BackendConfig) IsReady() bool {
	return b.ready
}

// SetReady marks the backend as ready or not.
func (b *BackendConfig) SetReady(ready bool) {
	b.ready = ready
}

// GetNetworkName returns the Docker network name for this backend.
func (b *BackendConfig) GetNetworkName() string {
	return b.networkName
}

// SetNetworkName sets the Docker network name.
func (b *BackendConfig) SetNetworkName(name string) {
	b.networkName = name
}

// ToContainerConfig converts the backend config to Docker API container config.
func (b *BackendConfig) ToContainerConfig() (*container.Config, error) {
	ports, err := b.exposedPorts()
	if err != nil {
		return nil, err
	}
	cfg := &container.Config{
		Image:        b.Image,
		Labels:       b.Labels,
		ExposedPorts: ports,
	}

	if len(b.Command) > 0 {
		cfg.Cmd = []string(b.Command)
	}
	if len(b.Entrypoint) > 0 {
		cfg.Entrypoint = []string(b.Entrypoint)
	}
	if b.WorkingDir != "" {
		cfg.WorkingDir = b.WorkingDir
	}
	if b.User != "" {
		cfg.User = b.User
	}

	// Environment
	cfg.Env = b.Environment

	return cfg, nil
}

func (b *BackendConfig) exposedPorts() (network.PortSet, error) {
	if len(b.Expose) == 0 {
		return nil, nil
	}
	ports := make(network.PortSet, len(b.Expose))
	for _, value := range b.Expose {
		portRange, err := network.ParsePortRange(value)
		if err != nil {
			return nil, fmt.Errorf("backend %s has invalid exposed port %q: %w", b.ContainerName, value, err)
		}
		for port := range portRange.All() {
			ports[port] = struct{}{}
		}
	}
	return ports, nil
}

func (b *BackendConfig) dnsAddresses() ([]netip.Addr, error) {
	if len(b.DNS) == 0 {
		return nil, nil
	}
	addresses := make([]netip.Addr, 0, len(b.DNS))
	for _, value := range b.DNS {
		address, err := netip.ParseAddr(value)
		if err != nil {
			return nil, fmt.Errorf("backend %s has invalid DNS address %q: %w", b.ContainerName, value, err)
		}
		addresses = append(addresses, address)
	}
	return addresses, nil
}

// ToHostConfig converts the backend config to Docker API host config.
func (b *BackendConfig) ToHostConfig(publishPorts bool) (*container.HostConfig, error) {
	dns, err := b.dnsAddresses()
	if err != nil {
		return nil, err
	}
	hc := &container.HostConfig{
		Privileged:     b.Privileged,
		ReadonlyRootfs: b.ReadOnly,
		CapAdd:         b.CapAdd,
		CapDrop:        b.CapDrop,
		DNS:            dns,
		ExtraHosts:     b.ExtraHosts,
	}

	// Restart policy
	switch b.Restart {
	case "always":
		hc.RestartPolicy = container.RestartPolicy{Name: container.RestartPolicyAlways}
	case "unless-stopped":
		hc.RestartPolicy = container.RestartPolicy{Name: container.RestartPolicyUnlessStopped}
	case "on-failure":
		hc.RestartPolicy = container.RestartPolicy{Name: container.RestartPolicyOnFailure}
	case "no", "":
		hc.RestartPolicy = container.RestartPolicy{Name: container.RestartPolicyDisabled}
	}

	// Binds (volumes in short syntax)
	if len(b.Volumes) > 0 {
		hc.Binds = b.Volumes
	}

	// Tmpfs
	if len(b.Tmpfs) > 0 {
		hc.Tmpfs = make(map[string]string)
		for _, t := range b.Tmpfs {
			parts := strings.SplitN(t, ":", 2)
			if len(parts) == 2 {
				hc.Tmpfs[parts[0]] = parts[1]
			} else {
				hc.Tmpfs[parts[0]] = ""
			}
		}
	}

	// Port bindings (only when publishing ports, i.e. outside Docker)
	if publishPorts && len(b.Expose) > 0 {
		ports, err := b.exposedPorts()
		if err != nil {
			return nil, err
		}
		loopback := netip.AddrFrom4([4]byte{127, 0, 0, 1})
		hc.PortBindings = make(network.PortMap, len(ports))
		for port := range ports {
			hc.PortBindings[port] = []network.PortBinding{{HostIP: loopback}}
		}
	}

	// Network mode
	if b.NetworkMode != "" {
		hc.NetworkMode = container.NetworkMode(b.NetworkMode)
	}

	return hc, nil
}

// Validate checks that required fields are present.
func (b *BackendConfig) Validate(serverHost string) error {
	if b.ContainerName == "" {
		return fmt.Errorf("server[%s]: backend missing container_name", serverHost)
	}
	if b.Image == "" {
		return fmt.Errorf("server[%s]: backend %s missing image", serverHost, b.ContainerName)
	}
	if b.VirtualPath == "" {
		return fmt.Errorf("server[%s]: backend %s missing virtual_path", serverHost, b.ContainerName)
	}
	if !strings.HasPrefix(b.VirtualPath, "/") {
		return fmt.Errorf("server[%s]: backend %s virtual_path must start with /", serverHost, b.ContainerName)
	}
	if b.ContainerPath != "" && !strings.HasPrefix(b.ContainerPath, "/") {
		return fmt.Errorf("server[%s]: backend %s container_path must start with /", serverHost, b.ContainerName)
	}
	if _, err := b.exposedPorts(); err != nil {
		return fmt.Errorf("server[%s]: %w", serverHost, err)
	}
	if _, err := b.dnsAddresses(); err != nil {
		return fmt.Errorf("server[%s]: %w", serverHost, err)
	}
	return nil
}
