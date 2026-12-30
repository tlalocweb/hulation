package backend

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/api/types/registry"
	"github.com/moby/moby/client"
	"github.com/tlalocweb/hulation/log"
)

// Manager manages Docker containers for backend services.
type Manager struct {
	mu         sync.Mutex
	cli        *client.Client
	inDocker   bool
	selfID     string                     // own container ID (if running in Docker)
	networks   map[string]string          // serverHost -> networkID
	containers map[string]string          // containerName -> containerID
	registries map[string]*RegistryConfig // registry server host -> config
	logCfg     *LogConfig                 // global log-passthrough config (may be nil)
	// logCancels lets us tear down the per-container log goroutine
	// when the container is stopped/removed.
	logCancels map[string]context.CancelFunc
}

// NewManager creates a new backend manager with a Docker client.
// registries is a map of user-defined name -> RegistryConfig (may be nil).
// logCfg controls backend stdout/stderr passthrough into hula's log
// stream. nil receiver = passthrough on, colorized.
func NewManager(registries map[string]*RegistryConfig, logCfg *LogConfig) (*Manager, error) {
	cli, err := client.New(client.FromEnv)
	if err != nil {
		return nil, fmt.Errorf("failed to create Docker client: %w", err)
	}

	// Verify Docker is reachable
	ctx := context.Background()
	_, err = cli.Ping(ctx, client.PingOptions{NegotiateAPIVersion: true})
	if err != nil {
		cli.Close()
		return nil, fmt.Errorf("Docker daemon not reachable: %w", err)
	}

	inDocker := IsRunningInDocker()
	selfID := ""
	if inDocker {
		selfID = GetSelfContainerID()
		if selfID != "" {
			log.Infof("backend: running inside Docker, self container ID: %s", selfID)
		} else {
			log.Warnf("backend: detected Docker environment but could not determine own container ID")
		}
	} else {
		log.Infof("backend: running outside Docker, will publish ports to host")
	}

	// Build server-keyed registry lookup map
	regByServer := make(map[string]*RegistryConfig)
	for _, reg := range registries {
		if reg.Server != "" {
			regByServer[reg.Server] = reg
		}
	}

	return &Manager{
		cli:        cli,
		inDocker:   inDocker,
		selfID:     selfID,
		networks:   make(map[string]string),
		containers: make(map[string]string),
		registries: regByServer,
		logCfg:     logCfg,
		logCancels: make(map[string]context.CancelFunc),
	}, nil
}

// Close closes the Docker client.
func (m *Manager) Close() error {
	if m.cli != nil {
		return m.cli.Close()
	}
	return nil
}

// Package-level global so the shutdown path can reach the Manager
// that was constructed inside preloadSlowSubsystems. Without this
// the manager goes out of scope after backends start, and SIGTERM
// to hula leaves every backend container running with stale env.
var (
	globalManager   *Manager
	globalManagerMu sync.RWMutex
)

// SetGlobalManager publishes mgr so RunUnified's shutdown handler
// can call StopAll on the same Manager that started the backends.
func SetGlobalManager(mgr *Manager) {
	globalManagerMu.Lock()
	defer globalManagerMu.Unlock()
	globalManager = mgr
}

// GetGlobalManager returns the published Manager, or nil if none
// was constructed (no backends configured, or NewManager failed).
func GetGlobalManager() *Manager {
	globalManagerMu.RLock()
	defer globalManagerMu.RUnlock()
	return globalManager
}

// StartBackendsForServer creates a Docker network for the server, pulls images,
// creates and starts all backend containers, then waits for health checks.
func (m *Manager) StartBackendsForServer(ctx context.Context, serverHost string, backends []*BackendConfig) error {
	if len(backends) == 0 {
		return nil
	}

	log.Infof("backend: starting %d backend(s) for server %s", len(backends), serverHost)

	// Create network for this server
	networkID, err := m.createNetwork(ctx, serverHost)
	if err != nil {
		return fmt.Errorf("failed to create network for server %s: %w", serverHost, err)
	}
	m.mu.Lock()
	m.networks[serverHost] = networkID
	m.mu.Unlock()

	netName := networkNameForServer(serverHost)

	// Connect hulation to the network if running inside Docker
	if err := m.connectSelfToNetwork(ctx, networkID); err != nil {
		return err
	}

	// Start each backend
	for _, b := range backends {
		b.SetNetworkName(netName)

		if err := m.pullImage(ctx, b.Image); err != nil {
			return err
		}

		if err := m.createAndStartContainer(ctx, b, networkID, netName); err != nil {
			return err
		}

		// Resolve the address for proxying
		m.resolveAddress(b)

		// Wait for the backend to be healthy
		if err := m.waitForHealthy(ctx, b); err != nil {
			log.Warnf("backend: %s health check failed: %s (will still attempt to proxy)", b.ContainerName, err)
			// Mark as ready anyway — the health check is best-effort
			b.SetReady(true)
		}

		log.Infof("backend: %s started (addr=%s, virtual_path=%s -> container_path=%s)",
			b.ContainerName, b.GetResolvedAddr(), b.VirtualPath, b.ContainerPath)
	}

	return nil
}

// StopBackendsForServer stops and removes all containers for a server,
// then removes the server's Docker network.
func (m *Manager) StopBackendsForServer(ctx context.Context, serverHost string, backends []*BackendConfig) error {
	for _, b := range backends {
		if err := m.stopAndRemoveContainer(ctx, b); err != nil {
			log.Errorf("backend: error stopping container %s: %s", b.ContainerName, err)
		}
	}
	return m.removeNetwork(ctx, serverHost)
}

// StopAll stops all managed containers and removes all networks.
func (m *Manager) StopAll(ctx context.Context) error {
	m.mu.Lock()
	containersCopy := make(map[string]string, len(m.containers))
	for k, v := range m.containers {
		containersCopy[k] = v
	}
	networksCopy := make(map[string]string, len(m.networks))
	for k, v := range m.networks {
		networksCopy[k] = v
	}
	// Cancel all per-container log-passthrough goroutines.
	for name, cancel := range m.logCancels {
		cancel()
		delete(m.logCancels, name)
	}
	m.mu.Unlock()

	// Stop all containers
	for name, id := range containersCopy {
		log.Infof("backend: stopping container %s (%s)", name, id[:12])
		timeout := 10 // seconds
		_, err := m.cli.ContainerStop(ctx, id, client.ContainerStopOptions{Timeout: &timeout})
		if err != nil {
			log.Errorf("backend: error stopping container %s: %s", name, err)
		}
		_, err = m.cli.ContainerRemove(ctx, id, client.ContainerRemoveOptions{Force: true})
		if err != nil {
			log.Errorf("backend: error removing container %s: %s", name, err)
		}
	}

	// Remove all networks
	for serverHost, networkID := range networksCopy {
		// Disconnect self first
		if m.inDocker && m.selfID != "" {
			_, _ = m.cli.NetworkDisconnect(ctx, networkID, client.NetworkDisconnectOptions{Container: m.selfID, Force: true})
		}
		_, err := m.cli.NetworkRemove(ctx, networkID, client.NetworkRemoveOptions{})
		if err != nil {
			log.Errorf("backend: error removing network for %s: %s", serverHost, err)
		} else {
			log.Infof("backend: removed network for server %s", serverHost)
		}
	}

	m.mu.Lock()
	m.containers = make(map[string]string)
	m.networks = make(map[string]string)
	m.mu.Unlock()

	return nil
}

// pullImage pulls a Docker image, using registry credentials if configured.
// If the image already exists locally, the pull is skipped.
func (m *Manager) pullImage(ctx context.Context, imageName string) error {
	// Check if image exists locally
	_, err := m.cli.ImageInspect(ctx, imageName)
	if err == nil {
		log.Infof("backend: image %s found locally, skipping pull", imageName)
		return nil
	}

	log.Infof("backend: pulling image %s", imageName)

	pullOpts := client.ImagePullOptions{}
	if auth := m.getAuthForImage(imageName); auth != "" {
		pullOpts.RegistryAuth = auth
		log.Debugf("backend: using registry credentials for %s", imageName)
	}

	pull, err := m.cli.ImagePull(ctx, imageName, pullOpts)
	if err != nil {
		return fmt.Errorf("failed to pull image %s: %w", imageName, err)
	}
	if err := pull.Wait(ctx); err != nil {
		return fmt.Errorf("failed to pull image %s: %w", imageName, err)
	}
	log.Infof("backend: pulled image %s", imageName)
	return nil
}

// getAuthForImage returns the base64-encoded registry auth for the given image,
// or "" if no matching registry is configured.
func (m *Manager) getAuthForImage(imageName string) string {
	// Docker image names: registry.io/user/repo:tag or just repo:tag (Docker Hub)
	parts := strings.SplitN(imageName, "/", 2)
	if len(parts) < 2 {
		return ""
	}

	registryHost := parts[0]
	// Only treat as a registry if it contains a dot or colon
	// (otherwise it's a Docker Hub user/org like "library/nginx")
	if !strings.Contains(registryHost, ".") && !strings.Contains(registryHost, ":") {
		return ""
	}

	reg, ok := m.registries[registryHost]
	if !ok {
		return ""
	}

	authConfig := registry.AuthConfig{
		Username:      reg.Username,
		Password:      reg.Password,
		ServerAddress: reg.Server,
	}
	encoded, err := json.Marshal(authConfig)
	if err != nil {
		log.Errorf("backend: failed to encode registry auth for %s: %s", registryHost, err)
		return ""
	}
	return base64.URLEncoding.EncodeToString(encoded)
}

// createAndStartContainer creates and starts a Docker container for a backend.
func (m *Manager) createAndStartContainer(ctx context.Context, b *BackendConfig, networkID, netName string) error {
	// Check if container already exists
	inspect, inspectErr := m.cli.ContainerInspect(ctx, b.ContainerName, client.ContainerInspectOptions{})
	if inspectErr == nil {
		existing := inspect.Container
		if existing.State != nil && existing.State.Running {
			log.Infof("backend: container %s already running (id=%s)", b.ContainerName, existing.ID[:12])
			b.SetContainerID(existing.ID)
			m.mu.Lock()
			m.containers[b.ContainerName] = existing.ID
			m.mu.Unlock()
			// Adopt path: kick off log passthrough for the surviving
			// container so a hula restart still streams its logs.
			// Without this, only freshly-started containers stream,
			// and a "hula restart with backends already up" produces
			// no per-backend log output.
			m.startLogPassthrough(b)
			return nil
		}
	}

	containerCfg, err := b.ToContainerConfig()
	if err != nil {
		return err
	}
	hostCfg, err := b.ToHostConfig(!m.inDocker)
	if err != nil {
		return err
	}
	if inspectErr == nil {
		log.Infof("backend: removing stopped container %s", b.ContainerName)
		_, _ = m.cli.ContainerRemove(ctx, inspect.Container.ID, client.ContainerRemoveOptions{Force: true})
	}

	// Networking: attach to the server's network
	networkingCfg := &network.NetworkingConfig{
		EndpointsConfig: map[string]*network.EndpointSettings{
			netName: {
				NetworkID: networkID,
			},
		},
	}

	resp, err := m.cli.ContainerCreate(ctx, client.ContainerCreateOptions{
		Config: containerCfg, HostConfig: hostCfg, NetworkingConfig: networkingCfg, Name: b.ContainerName,
	})
	if err != nil {
		return fmt.Errorf("failed to create container %s: %w", b.ContainerName, err)
	}

	if len(resp.Warnings) > 0 {
		for _, w := range resp.Warnings {
			log.Warnf("backend: container %s warning: %s", b.ContainerName, w)
		}
	}

	b.SetContainerID(resp.ID)
	m.mu.Lock()
	m.containers[b.ContainerName] = resp.ID
	m.mu.Unlock()

	// Start the container
	_, err = m.cli.ContainerStart(ctx, resp.ID, client.ContainerStartOptions{})
	if err != nil {
		return fmt.Errorf("failed to start container %s: %w", b.ContainerName, err)
	}

	log.Infof("backend: started container %s (id=%s)", b.ContainerName, resp.ID[:12])
	m.startLogPassthrough(b)
	return nil
}

// startLogPassthrough wires stdout/stderr → hula log stream for a
// backend container, with a per-container colorized prefix. The
// merged config picks up any per-backend override from b.Logs over
// the global m.logCfg. Called from both the create path and the
// adopt-existing path so a hula restart re-attaches to surviving
// backends.
func (m *Manager) startLogPassthrough(b *BackendConfig) {
	logCfg := mergeLogConfig(m.logCfg, b.Logs)
	enabled, colored := logCfg.Effective()
	if !enabled {
		return
	}
	streamCtx, cancel := context.WithCancel(context.Background())
	m.mu.Lock()
	// If a previous instance was still streaming (e.g. adopt path
	// after a previous adopt of the same container), cancel it.
	if prev, ok := m.logCancels[b.ContainerName]; ok {
		prev()
	}
	m.logCancels[b.ContainerName] = cancel
	m.mu.Unlock()
	streamContainerLogs(streamCtx, m.cli, b.ContainerName, colored)
}

// mergeLogConfig picks the per-backend override when set, otherwise
// the global config. Both may be nil (both nil → defaults).
// LogConfig has only two bool fields, so a "partial" override has no
// meaning — a backend block either fully replaces the global or
// inherits it.
func mergeLogConfig(global, override *LogConfig) *LogConfig {
	if override != nil {
		return override
	}
	return global
}

// stopAndRemoveContainer stops and removes a single container.
func (m *Manager) stopAndRemoveContainer(ctx context.Context, b *BackendConfig) error {
	id := b.GetContainerID()
	if id == "" {
		return nil
	}

	timeout := 10
	_, err := m.cli.ContainerStop(ctx, id, client.ContainerStopOptions{Timeout: &timeout})
	if err != nil {
		log.Warnf("backend: error stopping container %s: %s", b.ContainerName, err)
	}

	_, err = m.cli.ContainerRemove(ctx, id, client.ContainerRemoveOptions{Force: true})
	if err != nil {
		return fmt.Errorf("failed to remove container %s: %w", b.ContainerName, err)
	}

	m.mu.Lock()
	delete(m.containers, b.ContainerName)
	if cancel, ok := m.logCancels[b.ContainerName]; ok {
		cancel()
		delete(m.logCancels, b.ContainerName)
	}
	m.mu.Unlock()

	log.Infof("backend: removed container %s", b.ContainerName)
	b.SetContainerID("")
	b.SetReady(false)
	return nil
}

// resolveAddress determines the address hulation should use to proxy to the backend.
func (m *Manager) resolveAddress(b *BackendConfig) {
	port := b.GetFirstExposedPort()

	if m.inDocker {
		// Inside Docker: address by container name on the shared network
		b.SetResolvedAddr(fmt.Sprintf("%s:%s", b.ContainerName, port))
		return
	}

	// Outside Docker: inspect the container to find the published host port
	inspect, err := m.cli.ContainerInspect(context.Background(), b.GetContainerID(), client.ContainerInspectOptions{})
	if err != nil {
		log.Warnf("backend: could not inspect container %s, falling back to localhost:%s", b.ContainerName, port)
		b.SetResolvedAddr(fmt.Sprintf("127.0.0.1:%s", port))
		return
	}

	if settings := inspect.Container.NetworkSettings; settings != nil {
		if hostPort := publishedHostPort(settings.Ports, port); hostPort != "" {
			b.SetResolvedAddr(fmt.Sprintf("127.0.0.1:%s", hostPort))
			return
		}
	}

	log.Warnf("backend: no published port found for %s, falling back to localhost:%s", b.ContainerName, port)
	b.SetResolvedAddr(fmt.Sprintf("127.0.0.1:%s", port))
}

// Prefer the TCP binding and only consider other protocols for the same port.
func publishedHostPort(ports network.PortMap, exposed string) string {
	wanted, err := network.ParsePort(exposed)
	if err != nil {
		return ""
	}
	if bindings := ports[wanted]; len(bindings) > 0 && bindings[0].HostPort != "" {
		return bindings[0].HostPort
	}
	for port, bindings := range ports {
		if port.Num() == wanted.Num() && len(bindings) > 0 && bindings[0].HostPort != "" {
			return bindings[0].HostPort
		}
	}
	return ""
}
