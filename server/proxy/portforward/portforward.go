package portforward

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/xhd2015/ai-critic/server/cloudflare/unified_tunnel"
	"github.com/xhd2015/ai-critic/server/cmdjson"
	"github.com/xhd2015/ai-critic/server/config"
	"github.com/xhd2015/ai-critic/server/domains"
	"github.com/xhd2015/ai-critic/server/jsonfile"
)

// PortProtectionConfig holds the list of protected ports
type PortProtectionConfig struct {
	ProtectedPorts map[int]bool `json:"protected_ports"`
}

var protectedPortsFile = jsonfile.New[PortProtectionConfig](config.DataDir + "/port-protection.json")

func init() {
	protectedPortsFile.Load()
}

func isPortProtected(port int) bool {
	data := protectedPortsFile.MustGet()
	return data.ProtectedPorts[port]
}

func addProtectedPort(port int) error {
	return protectedPortsFile.Update(func(cfg *PortProtectionConfig) error {
		if cfg.ProtectedPorts == nil {
			cfg.ProtectedPorts = make(map[int]bool)
		}
		cfg.ProtectedPorts[port] = true
		return nil
	})
}

func removeProtectedPort(port int) error {
	return protectedPortsFile.Update(func(cfg *PortProtectionConfig) error {
		if cfg.ProtectedPorts == nil {
			return nil
		}
		delete(cfg.ProtectedPorts, port)
		return nil
	})
}

// PortStatuses defines the possible states
const (
	StatusActive     = "active"
	StatusConnecting = "connecting"
	StatusError      = "error"
	StatusStopped    = "stopped"
)

// Provider names
const (
	ProviderLocaltunnel      = "localtunnel"
	ProviderCloudflareQuick  = "cloudflare_quick"
	ProviderCloudflareTunnel = "cloudflare_tunnel"
	ProviderCloudflareOwned  = "cloudflare_owned"
)

// PortForwardType represents the type of port forward source
type PortForwardType string

const (
	PortForwardTypePortForward PortForwardType = "port_forward" // User-added port forwards
	PortForwardTypeDomain      PortForwardType = "domain"       // Domain tunnels (core group)
	PortForwardTypeExposedURL  PortForwardType = "exposed_url"  // Exposed URLs
	PortForwardTypeOpenCode    PortForwardType = "opencode"     // OpenCode web server
	PortForwardTypeExtra       PortForwardType = "extra"        // User extra mappings
)

// TunnelResult is sent by providers when the tunnel URL is ready or an error occurs
type TunnelResult struct {
	PublicURL string
	Err       error
}

// TunnelHandle represents a running tunnel that can be stopped
type TunnelHandle struct {
	// Result receives the public URL (or error) when the tunnel is ready.
	// Providers must send exactly one value.
	Result <-chan TunnelResult
	// Stop kills the tunnel process
	Stop func()
	// Logs captures the process output for debugging
	Logs *LogBuffer
}

// Provider is the interface that tunnel providers must implement
type Provider interface {
	// Name returns the provider's identifier (e.g. "localtunnel", "cloudflared")
	Name() string
	// DisplayName returns a human-readable name
	DisplayName() string
	// Description returns a short description of the provider
	Description() string
	// Available returns true if the provider's dependencies are installed
	Available() bool
	// Start begins tunneling the given local port and returns a handle.
	// The hostname parameter is an optional hint for the desired public hostname (used by Cloudflare providers).
	Start(port int, hostname string) (*TunnelHandle, error)
}

// PortForward represents a single port forward entry (API response)
type PortForward struct {
	ID        string               `json:"id,omitempty"`
	Target    *config.OriginTarget `json:"target,omitempty"`
	LocalPort int                  `json:"localPort"`
	Label     string               `json:"label"`
	PublicURL string               `json:"publicUrl"`
	Status    string               `json:"status"`
	Provider  string               `json:"provider"`
	Error     string               `json:"error,omitempty"`
	Bootstrap bool                 `json:"bootstrap,omitempty"` // true if started during server bootstrap (e.g., domain tunnels)
	Type      PortForwardType      `json:"type"`                // source type
	Auth      *config.PortAuth     `json:"auth,omitempty"`
}

// tunnel represents a running tunnel
type tunnel struct {
	originPort int
	id         string
	target     config.OriginTarget
	port       int
	label      string
	provider   string
	publicURL  string
	status     string
	errMsg     string
	stop       func()
	closeAuth  func()
	hopAlive   func() bool
	logs       *LogBuffer
	auth       config.PortAuth
}

// Manager manages port forwards using registered providers
type Manager struct {
	mu             sync.Mutex
	tunnels        map[string]*tunnel  // keyed by stable mapping ID
	providers      map[string]Provider // keyed by provider name
	subscribers    map[int]chan []PortForward
	nextSubID      int
	authSecretPath string
	now            func() time.Time
	restoreMu      sync.Mutex
	restore        map[string]*restoreAttempt
	restoreStop    chan struct{}
}

// NewManager creates a new port forward manager
func NewManager() *Manager {
	return &Manager{
		tunnels:     make(map[string]*tunnel),
		providers:   make(map[string]Provider),
		subscribers: make(map[int]chan []PortForward),
	}
}

// Subscribe returns a channel that receives the full port list on every change.
func (m *Manager) Subscribe() (int, <-chan []PortForward) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id := m.nextSubID
	m.nextSubID++
	ch := make(chan []PortForward, 8)
	m.subscribers[id] = ch
	return id, ch
}

// Unsubscribe removes a subscriber.
func (m *Manager) Unsubscribe(id int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if ch, ok := m.subscribers[id]; ok {
		close(ch)
		delete(m.subscribers, id)
	}
}

// notifySubscribers sends the current port list to all subscribers.
// Must be called with m.mu held.
func (m *Manager) notifySubscribers() {
	if len(m.subscribers) == 0 {
		return
	}
	ports := m.listLocked()
	for _, ch := range m.subscribers {
		// Non-blocking send — drop if subscriber is slow
		select {
		case ch <- ports:
		default:
		}
	}
}

// listLocked returns the port list. Must be called with m.mu held.
func (m *Manager) listLocked() []PortForward {
	result := make([]PortForward, 0, len(m.tunnels))
	for _, t := range m.tunnels {
		result = append(result, t.asPortForward(false))
	}
	sort.Slice(result, func(i, j int) bool {
		return result[i].LocalPort < result[j].LocalPort
	})
	return result
}

// RegisterProvider adds a provider to the manager
func (m *Manager) RegisterProvider(p Provider) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.providers[p.Name()] = p
}

// global singleton
var defaultManager = NewManager()

// GetDefaultManager returns the global port forward manager instance
func GetDefaultManager() *Manager {
	return defaultManager
}

// RegisterProvider registers a provider on the default manager
func RegisterDefaultProvider(p Provider) {
	defaultManager.RegisterProvider(p)
}

// List returns all port forwards, sorted by local port
func (m *Manager) List() []PortForward {
	m.mu.Lock()
	result := m.listLocked()
	m.mu.Unlock()

	// Include domain tunnels (bootstrap port forwards)
	serverPort := domains.GetServerPort()
	if serverPort > 0 {
		domainTunnels := domains.GetActiveDomainTunnels()
		for _, dt := range domainTunnels {
			// Map domain tunnel status to port forward status
			status := dt.Status
			if status == "stopped" {
				status = StatusStopped
			}

			result = append(result, PortForward{
				LocalPort: serverPort,
				Label:     dt.Domain,
				PublicURL: dt.TunnelURL,
				Status:    status,
				Provider:  "cloudflare_domain",
				Error:     dt.Error,
				Bootstrap: true,
				Type:      PortForwardTypeDomain,
			})
		}
	}

	// Include extension group mappings (exposed URLs, opencode webserver)
	result = append(result, m.getExtensionGroupMappings()...)

	// Include extra mappings from user-defined config
	result = append(result, m.getExtraMappings()...)

	sort.Slice(result, func(i, j int) bool {
		if result[i].LocalPort != result[j].LocalPort {
			return result[i].LocalPort < result[j].LocalPort
		}
		if result[i].Type != result[j].Type {
			return result[i].Type < result[j].Type
		}
		return result[i].Label < result[j].Label
	})
	return result
}

// getExtensionGroupMappings returns mappings from the extension tunnel group
func (m *Manager) getExtensionGroupMappings() []PortForward {
	var result []PortForward

	tgm := unified_tunnel.GetTunnelGroupManager()
	if tgm == nil {
		return result
	}

	extGroup := tgm.GetExtensionGroup()
	if extGroup == nil {
		return result
	}

	mappings := extGroup.ListMappings()
	for _, mapping := range mappings {
		port := parseServiceURL(mapping.Service)
		if port == 0 {
			continue
		}

		// Determine type based on ID pattern
		var pfType PortForwardType
		var label string

		switch {
		case strings.HasPrefix(mapping.ID, "exposed-"):
			pfType = PortForwardTypeExposedURL
			label = mapping.Hostname
		case strings.HasPrefix(mapping.ID, "port-"):
			if port == 4096 {
				pfType = PortForwardTypeOpenCode
				label = "opencode-web"
			} else {
				// Skip port forwards that are already in m.tunnels
				m.mu.Lock()
				if m.hasOriginPortLocked(port) {
					m.mu.Unlock()
					continue
				}
				m.mu.Unlock()
				pfType = PortForwardTypePortForward
				label = mapping.Hostname
			}
		default:
			continue
		}

		result = append(result, PortForward{
			LocalPort: port,
			Label:     label,
			PublicURL: "https://" + mapping.Hostname,
			Status:    StatusActive,
			Provider:  "extension",
			Type:      pfType,
		})
	}

	return result
}

// getExtraMappings returns user-defined extra mappings from config file
func (m *Manager) getExtraMappings() []PortForward {
	var result []PortForward

	tgm := unified_tunnel.GetTunnelGroupManager()
	if tgm == nil {
		return result
	}

	// Load extra mappings from both core and extension groups
	groups := []*unified_tunnel.TunnelGroup{tgm.GetCoreGroup(), tgm.GetExtensionGroup()}

	for _, group := range groups {
		if group == nil {
			continue
		}

		cfg, err := group.LoadExtraMappingsFile()
		if err != nil || cfg == nil {
			continue
		}

		for _, em := range cfg.Mappings {
			port := parseServiceURL(em.LocalURL)
			if port == 0 {
				continue
			}

			result = append(result, PortForward{
				LocalPort: port,
				Label:     em.Domain,
				PublicURL: "https://" + em.Domain,
				Status:    StatusActive,
				Provider:  "extra",
				Type:      PortForwardTypeExtra,
			})
		}
	}

	return result
}

// parseServiceURL extracts port from service URL like "http://localhost:4096"
func parseServiceURL(service string) int {
	u, err := url.Parse(service)
	if err != nil {
		return 0
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		return 0
	}
	return port
}
func (m *Manager) hasOriginPortLocked(port int) bool {
	for _, t := range m.tunnels {
		if t.originPort == port || (t.originPort == 0 && t.port == port) {
			return true
		}
	}
	return false
}

func isCloudflareHostnameProvider(provider string) bool {
	return provider == ProviderCloudflareOwned || provider == ProviderCloudflareTunnel
}

func sameForwardHostname(a string, b string) bool {
	return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
}

// Remove retains the legacy, unambiguous port selector for service callers.
func (m *Manager) Remove(port int) error { return m.RemoveSelector(strconv.Itoa(port)) }

func (m *Manager) RemoveSelector(selector string) error {
	m.mu.Lock()
	id, err := m.mappingIDLocked(selector)
	if err != nil {
		m.mu.Unlock()
		return err
	}
	t := m.tunnels[id]
	delete(m.tunnels, id)
	m.notifySubscribers()
	m.mu.Unlock()
	stopTunnel(t)
	return nil
}

// ListProviders returns info about all registered providers
func (m *Manager) ListProviders() []providerInfo {
	m.mu.Lock()
	defer m.mu.Unlock()

	result := make([]providerInfo, 0, len(m.providers))
	for _, p := range m.providers {
		result = append(result, providerInfo{
			ID:          p.Name(),
			Name:        p.DisplayName(),
			Description: p.Description(),
			Available:   p.Available(),
		})
	}
	return result
}

// GetLogs returns log lines for a specific port
func (m *Manager) GetLogs(port int) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	t, exists := m.tunnels[config.LocalMappingID(port)]
	if !exists {
		return nil, fmt.Errorf("port %d is not being forwarded", port)
	}
	if t.logs == nil {
		return []string{}, nil
	}
	return t.logs.Lines(), nil
}

// LocalPortInfo represents a locally listening port
type LocalPortInfo struct {
	Port    int    `json:"port"`
	PID     int    `json:"pid"`
	PPID    int    `json:"ppid"`
	Command string `json:"command"`
	Cmdline string `json:"cmdline"`
}

// getListeningPorts returns all TCP listening ports with their PIDs, PPIDs and full command lines
func getListeningPorts() ([]LocalPortInfo, error) {
	// Use lsof to get listening TCP ports
	cmd := exec.Command("lsof", "-iTCP", "-sTCP:LISTEN", "-n", "-P")
	output, err := cmd.Output()
	if err != nil {
		// Check if lsof is not found in PATH
		if execErr, ok := err.(*exec.Error); ok && execErr.Err == exec.ErrNotFound {
			return nil, fmt.Errorf("lsof not installed: required to detect local listening ports. Install lsof (macOS: brew install lsof, Linux: apt-get install lsof)")
		}
		return nil, fmt.Errorf("failed to run lsof: %w", err)
	}

	// Collect unique PIDs and basic info from lsof
	type lsofEntry struct {
		port    int
		pid     int
		command string
	}
	var entries []lsofEntry
	pidSet := make(map[int]struct{})

	lines := strings.Split(string(output), "\n")
	for i, line := range lines {
		if i == 0 || strings.TrimSpace(line) == "" {
			continue
		}

		// lsof columns: COMMAND PID USER FD TYPE DEVICE SIZE/OFF NODE NAME
		fields := strings.Fields(line)
		if len(fields) < 9 {
			continue
		}

		command := fields[0]
		pid, err := strconv.Atoi(fields[1])
		if err != nil {
			continue
		}

		// Parse NAME column which contains IP:PORT
		nameField := fields[8]
		port := 0
		if idx := strings.LastIndex(nameField, ":"); idx != -1 {
			portStr := nameField[idx+1:]
			port, _ = strconv.Atoi(portStr)
		}

		if port > 0 {
			entries = append(entries, lsofEntry{port: port, pid: pid, command: command})
			pidSet[pid] = struct{}{}
		}
	}

	// Batch-fetch ppid and full cmdline for all PIDs via ps
	ppidMap, cmdlineMap := fetchProcessDetails(pidSet)

	// Build result
	ports := make([]LocalPortInfo, 0, len(entries))
	for _, e := range entries {
		ports = append(ports, LocalPortInfo{
			Port:    e.port,
			PID:     e.pid,
			PPID:    ppidMap[e.pid],
			Command: e.command,
			Cmdline: cmdlineMap[e.pid],
		})
	}

	sort.Slice(ports, func(i, j int) bool {
		return ports[i].Port < ports[j].Port
	})

	return ports, nil
}

// fetchProcessDetails uses ps to get ppid and full command line for a set of PIDs.
func fetchProcessDetails(pidSet map[int]struct{}) (ppidMap map[int]int, cmdlineMap map[int]string) {
	ppidMap = make(map[int]int, len(pidSet))
	cmdlineMap = make(map[int]string, len(pidSet))

	if len(pidSet) == 0 {
		return
	}

	// Build comma-separated PID list
	pidStrs := make([]string, 0, len(pidSet))
	for pid := range pidSet {
		pidStrs = append(pidStrs, strconv.Itoa(pid))
	}

	// ps -o pid=,ppid=,command= -p <pids>
	cmd := exec.Command("ps", "-o", "pid=,ppid=,command=", "-p", strings.Join(pidStrs, ","))
	output, err := cmd.Output()
	if err != nil {
		return
	}

	for _, line := range strings.Split(string(output), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		// Format: "  PID  PPID COMMAND..."
		// Fields are space-separated, but command may contain spaces
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		pid, err := strconv.Atoi(fields[0])
		if err != nil {
			continue
		}
		ppid, err := strconv.Atoi(fields[1])
		if err != nil {
			continue
		}
		// Rejoin remaining fields as the full command line
		cmdline := strings.Join(fields[2:], " ")
		ppidMap[pid] = ppid
		cmdlineMap[pid] = cmdline
	}

	return
}

// --- HTTP API ---

// RegisterAPI registers the port forwarding API endpoints
func RegisterAPI(mux *http.ServeMux) {
	mux.HandleFunc("/api/ports", handlePorts)
	mux.HandleFunc("/api/ports/target-check", handleTargetCheck)
	mux.HandleFunc("/api/ports/mappings", handleSavedMappings)
	mux.HandleFunc("/api/ports/events", handlePortEvents)
	// One stream for both port sections: two permanent EventSource connections
	// exhausted a third of the browser's six HTTP/1.1 slots per origin and made
	// the rest of the page queue (invisible over h2, costly on a direct
	// ZeroTier link at ~160ms RTT).
	mux.HandleFunc("/api/ports/stream", handleCombinedPortEvents)
	mux.HandleFunc("/api/ports/providers", handleProviders)
	mux.HandleFunc("/api/ports/logs", handlePortLogs)
	mux.HandleFunc("/api/ports/diagnostics", handleDiagnostics)
	mux.HandleFunc("/api/ports/local", handleLocalPorts)
	mux.HandleFunc("/api/ports/local/kill", handleKillProcess)
	mux.HandleFunc("/api/ports/local/events", handleLocalPortEvents)
	mux.HandleFunc("/api/ports/protected", handleProtectedPorts)
	mux.HandleFunc("/api/ports/mapping-names", handlePortMappingNames)
	mux.HandleFunc("/api/ports/mapping-auth", handlePortMappingAuth)
	mux.HandleFunc("/api/ports/tunnel-groups", handleTunnelGroups)
	mux.HandleFunc("/api/ports/restart-dns", handleRestartDNS)
	mux.HandleFunc("/api/ports/ensure-tunnel", handleEnsureTunnel)
}

func handleLocalPorts(w http.ResponseWriter, r *http.Request) {
	ports, err := getListeningPorts()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(ports)
}

func handleKillProcess(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	pidStr := r.URL.Query().Get("pid")
	portStr := r.URL.Query().Get("port")

	pid, err := strconv.Atoi(pidStr)
	if err != nil {
		http.Error(w, "invalid pid", http.StatusBadRequest)
		return
	}

	// Check if PID is 1 (init process - cannot kill)
	if pid == 1 {
		http.Error(w, "cannot kill init process (PID 1)", http.StatusForbidden)
		return
	}

	// Validate that the PID exists by checking if it's running
	err = syscall.Kill(pid, syscall.Signal(0))
	if err != nil {
		if err == syscall.ESRCH {
			http.Error(w, "process not found", http.StatusNotFound)
			return
		}
		// Permission denied means process exists but we can't signal it
		if err != syscall.EPERM {
			http.Error(w, fmt.Sprintf("failed to validate process: %v", err), http.StatusInternalServerError)
			return
		}
	}

	// Find what port this PID is listening on (if any)
	var listeningPort int
	ports, err := getListeningPorts()
	if err == nil {
		for _, p := range ports {
			if p.PID == pid {
				listeningPort = p.Port
				break
			}
		}
	}

	// Check if the port the process is listening on is protected
	if listeningPort > 0 && isPortProtected(listeningPort) {
		http.Error(w, "ask user to restart for you for port "+strconv.Itoa(listeningPort), http.StatusForbidden)
		return
	}

	// Check if port is protected (if port is explicitly specified)
	if portStr != "" {
		port, err := strconv.Atoi(portStr)
		if err == nil && isPortProtected(port) {
			http.Error(w, "ask user to restart for you for port "+strconv.Itoa(port), http.StatusForbidden)
			return
		}
	}

	cmd := exec.Command("kill", strconv.Itoa(pid))
	err = cmd.Run()
	if err != nil {
		http.Error(w, fmt.Sprintf("failed to kill process %d: %v", pid, err), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
}

func handleProtectedPorts(w http.ResponseWriter, r *http.Request) {
	data := protectedPortsFile.MustGet()
	protected := make([]int, 0, len(data.ProtectedPorts))
	for port := range data.ProtectedPorts {
		protected = append(protected, port)
	}
	sort.Ints(protected)

	switch r.Method {
	case http.MethodGet:
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string][]int{"protected_ports": protected})

	case http.MethodPost:
		portStr := r.URL.Query().Get("port")
		if portStr == "" {
			http.Error(w, "port is required", http.StatusBadRequest)
			return
		}
		port, err := strconv.Atoi(portStr)
		if err != nil {
			http.Error(w, "invalid port", http.StatusBadRequest)
			return
		}
		addProtectedPort(port)
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"status": "ok"})

	case http.MethodDelete:
		portStr := r.URL.Query().Get("port")
		if portStr == "" {
			http.Error(w, "port is required", http.StatusBadRequest)
			return
		}
		port, err := strconv.Atoi(portStr)
		if err != nil {
			http.Error(w, "invalid port", http.StatusBadRequest)
			return
		}
		removeProtectedPort(port)
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"status": "ok"})

	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleLocalPortEvents streams local listening ports via SSE, polling every 3 seconds.
func handleLocalPortEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming not supported", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	// Send initial state
	ports, err := getListeningPorts()
	if err != nil {
		// Send error and close connection for critical errors like missing lsof
		errMsg := err.Error()
		fmt.Fprintf(w, "data: {\"error\":%q,\"fatal\":true}\n\n", errMsg)
		flusher.Flush()
		return
	}
	data, _ := json.Marshal(ports)
	fmt.Fprintf(w, "data: %s\n\n", data)
	flusher.Flush()

	// Poll and send updates every 3 seconds until client disconnects
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()

	prevJSON := string(data)
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
			ports, err := getListeningPorts()
			if err != nil {
				continue
			}
			newData, _ := json.Marshal(ports)
			newJSON := string(newData)
			// Only send if data changed
			if newJSON == prevJSON {
				continue
			}
			prevJSON = newJSON
			fmt.Fprintf(w, "data: %s\n\n", newData)
			flusher.Flush()
		}
	}
}

func handlePorts(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		handleListPorts(w, r)
	case http.MethodPost:
		handleAddPort(w, r)
	case http.MethodPut:
		handleMappingWrite(w, r)
	case http.MethodDelete:
		handleRemovePort(w, r)
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

func handlePortEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming not supported", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	// Subscribe to changes
	subID, ch := defaultManager.Subscribe()
	defer defaultManager.Unsubscribe(subID)

	// The notification channel only contains locally managed forwards; always
	// rebuild the full view so bootstrap domains are not dropped. Bootstrap
	// recovery happens outside this manager, so poll for those changes too.
	var previous string
	send := func() bool {
		data, err := json.Marshal(defaultManager.List())
		if err != nil || string(data) == previous {
			return err == nil
		}
		if _, err := fmt.Fprintf(w, "data: %s\n\n", data); err != nil {
			return false
		}
		previous = string(data)
		flusher.Flush()
		return true
	}
	if !send() {
		return
	}
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case _, ok := <-ch:
			if !ok {
				return
			}
			if !send() {
				return
			}
		case <-ticker.C:
			if !send() {
				return
			}
		}
	}
}

func handleListPorts(w http.ResponseWriter, _ *http.Request) {
	ports := defaultManager.List()
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(ports)
}

type addPortRequest struct {
	Target     *config.OriginTarget `json:"target,omitempty"`
	Port       int                  `json:"port"`
	Label      string               `json:"label"`
	Provider   string               `json:"provider"`
	BaseDomain string               `json:"baseDomain"`
	Subdomain  string               `json:"subdomain"`
	Auth       *config.PortAuth     `json:"auth"`
}

func handleAddPort(w http.ResponseWriter, r *http.Request) { handleMappingWrite(w, r) }

func createdPortForward(pf *PortForward, auth config.PortAuth) *PortForward {
	if pf == nil {
		return pf
	}
	out := *pf
	if auth.Required {
		a := auth
		out.Auth = &a
	}
	return &out
}

func persistForwardAuth(port int, auth config.PortAuth) error {
	if !auth.Required {
		return config.DeletePortMappingAuth(port)
	}
	return config.SetPortMappingAuth(port, auth)
}

func handleRemovePort(w http.ResponseWriter, r *http.Request) { handleMappingRemove(w, r) }

type providerInfo struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Available   bool   `json:"available"`
}

func handlePortLogs(w http.ResponseWriter, r *http.Request) {
	selector := r.URL.Query().Get("id")
	if selector == "" {
		selector = r.URL.Query().Get("port")
	}
	if selector == "" {
		http.Error(w, "id or port parameter is required", 400)
		return
	}
	logs, err := defaultManager.GetLogsSelector(selector)
	if err != nil {
		http.Error(w, err.Error(), 404)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(logs)
}

func handleProviders(w http.ResponseWriter, _ *http.Request) {
	providers := defaultManager.ListProviders()
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(providers)
}

// --- Diagnostics ---

type diagnosticCheck struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Status      string `json:"status"` // "ok", "warning", "error"
	Description string `json:"description"`
}

type diagnosticsResponse struct {
	Overall string            `json:"overall"` // "ok", "warning", "error"
	Checks  []diagnosticCheck `json:"checks"`
}

// diagnosticsTTL bounds how long a probe result is reused. Every field it
// reports is a machine-level fact (config, whether cloudflared is installed,
// whether it is authenticated, the tunnel list), none of which changes within
// seconds. The probe spawns `cloudflared --version`, `tunnel list` and
// `tunnel info`, measured at 0.6-1.2s — far longer than the page that reads it
// takes to render, so uncached calls make the caller wait for nothing.
const diagnosticsTTL = 30 * time.Second

var (
	diagnosticsMu     sync.Mutex
	diagnosticsAt     time.Time
	diagnosticsCached *diagnosticsResponse
	// diagnosticsNow and diagnosticsProbe are test seams for TTL expiry and for
	// counting how many real probes a sequence of requests triggers.
	diagnosticsNow   = time.Now
	diagnosticsProbe = probeDiagnostics
)

// handleDiagnostics serves the cached probe result, or probes when the cache is
// cold or the caller asks for a fresh reading with ?refresh=1.
func handleDiagnostics(w http.ResponseWriter, r *http.Request) {
	force := r.URL.Query().Get("refresh") == "1"
	resp := diagnosticsSnapshot(force)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp)
}

// diagnosticsSnapshot returns the cached document, probing at most once per TTL
// per process. The lock is held across the probe so concurrent callers share one
// spawn instead of racing.
func diagnosticsSnapshot(force bool) *diagnosticsResponse {
	diagnosticsMu.Lock()
	defer diagnosticsMu.Unlock()
	now := diagnosticsNow()
	if !force && diagnosticsCached != nil && now.Sub(diagnosticsAt) < diagnosticsTTL {
		return diagnosticsCached
	}
	resp := diagnosticsProbe()
	diagnosticsAt = now
	diagnosticsCached = &resp
	return &resp
}

// resetDiagnosticsCache drops the cached probe (tests only).
func resetDiagnosticsCache() {
	diagnosticsMu.Lock()
	defer diagnosticsMu.Unlock()
	diagnosticsCached = nil
	diagnosticsAt = time.Time{}
}

// probeDiagnostics runs the real cloudflare checks. This is the expensive path:
// prefer diagnosticsSnapshot.
func probeDiagnostics() diagnosticsResponse {
	var checks []diagnosticCheck
	overall := "ok"

	// 1. Check if cloudflare_tunnel provider is configured
	cfgOk := false
	if cfg := config.Get(); cfg != nil {
		for _, p := range cfg.PortForwarding.Providers {
			if p.Type == ProviderCloudflareTunnel && p.IsEnabled() && p.Cloudflare != nil {
				cfgOk = true
				checks = append(checks, diagnosticCheck{
					ID:          "config",
					Label:       "Configuration",
					Status:      "ok",
					Description: fmt.Sprintf("Cloudflare tunnel configured with base_domain: %s", p.Cloudflare.BaseDomain),
				})
				break
			}
		}
	}
	if !cfgOk {
		checks = append(checks, diagnosticCheck{
			ID:          "config",
			Label:       "Configuration",
			Status:      "error",
			Description: "No cloudflare_tunnel provider configured in config. Add a port_forwarding.providers entry with type 'cloudflare_tunnel'.",
		})
		overall = "error"
	}

	// 2. Check if cloudflared is installed
	if IsCommandAvailable("cloudflared") {
		version := ""
		out, err := exec.Command("cloudflared", "--version").CombinedOutput()
		if err == nil {
			version = strings.TrimSpace(string(out))
		}
		checks = append(checks, diagnosticCheck{
			ID:          "installed",
			Label:       "cloudflared installed",
			Status:      "ok",
			Description: version,
		})
	} else {
		checks = append(checks, diagnosticCheck{
			ID:          "installed",
			Label:       "cloudflared installed",
			Status:      "error",
			Description: "cloudflared is not installed. Install it from https://developers.cloudflare.com/cloudflare-one/connections/connect-networks/downloads/",
		})
		if overall != "error" {
			overall = "error"
		}
	}

	// 3. Check if authenticated (has tunnel list access OR has cert.pem)
	if IsCommandAvailable("cloudflared") {
		// First try tunnel list
		result, err := cmdjson.Run[[]unified_tunnel.TunnelInfo](exec.Command("cloudflared", "tunnel", "list", "--output", "json"))
		if err == nil {
			description := "Authenticated and can list tunnels."
			if warning := result.Warning(); warning != "" {
				description += " Warning: " + warning
			}
			checks = append(checks, diagnosticCheck{
				ID:          "authenticated",
				Label:       "Cloudflare authenticated",
				Status:      "ok",
				Description: description,
			})
		} else {
			// Tunnel list failed, check for cert.pem as fallback
			homeDir, homeErr := os.UserHomeDir()
			if homeErr == nil {
				certPath := filepath.Join(homeDir, ".cloudflared", "cert.pem")
				if _, certErr := os.Stat(certPath); certErr == nil {
					// User has cert.pem, so authenticated
					checks = append(checks, diagnosticCheck{
						ID:          "authenticated",
						Label:       "Cloudflare authenticated",
						Status:      "ok",
						Description: "Authenticated via cert.pem (no tunnels yet).",
					})
				} else {
					// No cert.pem, not authenticated
					errStr := err.Error()
					if strings.Contains(errStr, "login") || strings.Contains(errStr, "auth") || strings.Contains(errStr, "certificate") {
						checks = append(checks, diagnosticCheck{
							ID:          "authenticated",
							Label:       "Cloudflare authenticated",
							Status:      "error",
							Description: "Not authenticated. Run 'cloudflared tunnel login' to authenticate.",
						})
						if overall != "error" {
							overall = "error"
						}
					} else {
						checks = append(checks, diagnosticCheck{
							ID:          "authenticated",
							Label:       "Cloudflare authenticated",
							Status:      "warning",
							Description: fmt.Sprintf("Could not verify authentication: %s", errStr),
						})
						if overall == "ok" {
							overall = "warning"
						}
					}
				}
			} else {
				// Can't determine home dir, not authenticated
				errStr := err.Error()
				if strings.Contains(errStr, "login") || strings.Contains(errStr, "auth") || strings.Contains(errStr, "certificate") {
					checks = append(checks, diagnosticCheck{
						ID:          "authenticated",
						Label:       "Cloudflare authenticated",
						Status:      "error",
						Description: "Not authenticated. Run 'cloudflared tunnel login' to authenticate.",
					})
					if overall != "error" {
						overall = "error"
					}
				} else {
					checks = append(checks, diagnosticCheck{
						ID:          "authenticated",
						Label:       "Cloudflare authenticated",
						Status:      "warning",
						Description: fmt.Sprintf("Could not verify authentication: %s", errStr),
					})
					if overall == "ok" {
						overall = "warning"
					}
				}
			}
		}
	}

	// 4. Check if the tunnel exists
	if cfgOk && IsCommandAvailable("cloudflared") {
		cfg := config.Get()
		for _, p := range cfg.PortForwarding.Providers {
			if p.Type == ProviderCloudflareTunnel && p.Cloudflare != nil {
				tunnelRef := p.Cloudflare.TunnelName
				if tunnelRef == "" {
					tunnelRef = p.Cloudflare.TunnelID
				}
				out, err := exec.Command("cloudflared", "tunnel", "info", tunnelRef).CombinedOutput()
				if err != nil {
					checks = append(checks, diagnosticCheck{
						ID:          "tunnel_exists",
						Label:       fmt.Sprintf("Tunnel '%s'", tunnelRef),
						Status:      "error",
						Description: fmt.Sprintf("Tunnel not found or error: %s", strings.TrimSpace(string(out))),
					})
					if overall != "error" {
						overall = "error"
					}
				} else {
					checks = append(checks, diagnosticCheck{
						ID:          "tunnel_exists",
						Label:       fmt.Sprintf("Tunnel '%s'", tunnelRef),
						Status:      "ok",
						Description: "Tunnel exists and is accessible.",
					})
				}
				break
			}
		}
	}

	// 5. Check credentials file
	if cfgOk {
		cfg := config.Get()
		for _, p := range cfg.PortForwarding.Providers {
			if p.Type == ProviderCloudflareTunnel && p.Cloudflare != nil {
				credFile := p.Cloudflare.CredentialsFile
				if credFile == "" {
					configPath := p.Cloudflare.ConfigPath
					if configPath == "" {
						configPath = "./cloudflared"
					}
					if p.Cloudflare.TunnelID != "" {
						credFile = fmt.Sprintf("%s/%s.json", configPath, p.Cloudflare.TunnelID)
					}
				}

				if credFile != "" {
					if _, err := os.Stat(credFile); err != nil {
						checks = append(checks, diagnosticCheck{
							ID:          "credentials",
							Label:       "Credentials file",
							Status:      "error",
							Description: fmt.Sprintf("Credentials file not found: %s", credFile),
						})
						if overall != "error" {
							overall = "error"
						}
					} else {
						checks = append(checks, diagnosticCheck{
							ID:          "credentials",
							Label:       "Credentials file",
							Status:      "ok",
							Description: fmt.Sprintf("Found: %s", credFile),
						})
					}
				}
				break
			}
		}
	}

	return diagnosticsResponse{
		Overall: overall,
		Checks:  checks,
	}
}

// --- Tunnel Groups API ---

type tunnelGroupInfo struct {
	Name     string                 `json:"name"`
	Running  bool                   `json:"running"`
	Mappings []tunnelMappingInfo    `json:"mappings"`
	Config   *tunnelGroupConfigInfo `json:"config,omitempty"`
}

type tunnelMappingInfo struct {
	ID       string `json:"id"`
	Hostname string `json:"hostname"`
	Service  string `json:"service"`
	Source   string `json:"source"`
}

type tunnelGroupConfigInfo struct {
	TunnelName string `json:"tunnel_name"`
	TunnelID   string `json:"tunnel_id"`
}

func handleTunnelGroups(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	tgm := unified_tunnel.GetTunnelGroupManager()
	groups := []tunnelGroupInfo{}

	for _, name := range []string{unified_tunnel.GroupCore, unified_tunnel.GroupExtension} {
		tg := tgm.GetGroup(name)
		if tg == nil {
			continue
		}

		info := tunnelGroupInfo{
			Name:     name,
			Running:  tg.IsRunning(),
			Mappings: []tunnelMappingInfo{},
		}

		if cfg := tg.GetConfig(); cfg != nil {
			info.Config = &tunnelGroupConfigInfo{
				TunnelName: cfg.TunnelName,
				TunnelID:   cfg.TunnelID,
			}
		}

		for _, m := range tg.ListMappings() {
			info.Mappings = append(info.Mappings, tunnelMappingInfo{
				ID:       m.ID,
				Hostname: m.Hostname,
				Service:  m.Service,
				Source:   m.Source,
			})
		}

		groups = append(groups, info)
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(groups)
}

func handleRestartDNS(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		Group    string `json:"group"`
		Hostname string `json:"hostname"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	if req.Hostname == "" {
		http.Error(w, "hostname is required", http.StatusBadRequest)
		return
	}

	groupName := req.Group
	if groupName == "" {
		groupName = unified_tunnel.GroupCore
	}

	tg := unified_tunnel.GetTunnelGroupManager().GetGroup(groupName)
	if tg == nil {
		http.Error(w, fmt.Sprintf("unknown tunnel group: %s", groupName), http.StatusBadRequest)
		return
	}

	cfg := tg.GetConfig()
	if cfg == nil {
		http.Error(w, "tunnel group not configured", http.StatusBadRequest)
		return
	}

	tunnelRef := cfg.TunnelName
	if tunnelRef == "" {
		tunnelRef = cfg.TunnelID
	}

	if err := unified_tunnel.CreateDNSRoute(tunnelRef, req.Hostname); err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{
		"status":   "ok",
		"message":  fmt.Sprintf("DNS route created for %s", req.Hostname),
		"hostname": req.Hostname,
	})
}

func handleEnsureTunnel(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		TunnelName string `json:"tunnel_name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	if req.TunnelName == "" {
		http.Error(w, "tunnel_name is required", http.StatusBadRequest)
		return
	}

	tunnelID, credFile, err := unified_tunnel.EnsureTunnelExists(req.TunnelName)
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{
		"status":           "ok",
		"tunnel_id":        tunnelID,
		"credentials_file": credFile,
	})
}

// handlePortMappingNames handles GET/POST/DELETE requests for port mapping names
func handlePortMappingNames(w http.ResponseWriter, r *http.Request) {
	handleMappingLegacyConfig(w, r, false)
}
