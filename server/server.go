package server

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/xhd2015/agent-pro/agent/exec/tool_resolve"
	"github.com/xhd2015/agent-pro/agent/streaming/sse"
	"github.com/xhd2015/ai-critic/server/actions"
	"github.com/xhd2015/ai-critic/server/agentrun"
	"github.com/xhd2015/ai-critic/server/agents"
	opencode_exposed "github.com/xhd2015/ai-critic/server/agents/opencode/exposed_opencode"
	"github.com/xhd2015/ai-critic/server/agents/web/cursorweb"
	customagentapi "github.com/xhd2015/ai-critic/server/api"
	serverappmon "github.com/xhd2015/ai-critic/server/appmon"
	"github.com/xhd2015/ai-critic/server/auth"
	"github.com/xhd2015/ai-critic/server/bookmarks"
	"github.com/xhd2015/ai-critic/server/browser"
	"github.com/xhd2015/ai-critic/server/checkpoint"
	cloudflareSettings "github.com/xhd2015/ai-critic/server/cloudflare"
	"github.com/xhd2015/ai-critic/server/cloudflare/unified_tunnel"
	servercloudflared "github.com/xhd2015/ai-critic/server/cloudflared"
	"github.com/xhd2015/ai-critic/server/cmdapi"
	serverconfig "github.com/xhd2015/ai-critic/server/config"
	"github.com/xhd2015/ai-critic/server/crontasks"
	serverdiskmon "github.com/xhd2015/ai-critic/server/diskmon"
	"github.com/xhd2015/ai-critic/server/domains"
	"github.com/xhd2015/ai-critic/server/downloads"
	"github.com/xhd2015/ai-critic/server/encrypt"
	"github.com/xhd2015/ai-critic/server/env"
	"github.com/xhd2015/ai-critic/server/eventbus"
	serverexec "github.com/xhd2015/ai-critic/server/exec"
	"github.com/xhd2015/ai-critic/server/exposedurls"
	"github.com/xhd2015/ai-critic/server/fakellm"
	"github.com/xhd2015/ai-critic/server/features"
	"github.com/xhd2015/ai-critic/server/filetransfer"
	"github.com/xhd2015/ai-critic/server/fileupload"
	servergit "github.com/xhd2015/ai-critic/server/git"
	"github.com/xhd2015/ai-critic/server/github"
	"github.com/xhd2015/ai-critic/server/gitp2p"
	servergomod "github.com/xhd2015/ai-critic/server/gomod"
	"github.com/xhd2015/ai-critic/server/gzipstatic"
	serverhostmon "github.com/xhd2015/ai-critic/server/hostmon"
	serverhostsvc "github.com/xhd2015/ai-critic/server/hostservices"
	"github.com/xhd2015/ai-critic/server/idlestream"
	"github.com/xhd2015/ai-critic/server/install"
	"github.com/xhd2015/ai-critic/server/keepalive"
	"github.com/xhd2015/ai-critic/server/localadhoc"
	"github.com/xhd2015/ai-critic/server/localclipboard"
	"github.com/xhd2015/ai-critic/server/localcommands"
	"github.com/xhd2015/ai-critic/server/localfiles"
	"github.com/xhd2015/ai-critic/server/localiterm2"
	"github.com/xhd2015/ai-critic/server/localskills"
	"github.com/xhd2015/ai-critic/server/localtemplates"
	"github.com/xhd2015/ai-critic/server/logs"
	servermachineanalyse "github.com/xhd2015/ai-critic/server/machineanalyse"
	servermachinebackup "github.com/xhd2015/ai-critic/server/machinebackup"
	"github.com/xhd2015/ai-critic/server/mockups"
	openclawapi "github.com/xhd2015/ai-critic/server/openclaw"
	"github.com/xhd2015/ai-critic/server/pod"
	serverprocmon "github.com/xhd2015/ai-critic/server/procmon"
	"github.com/xhd2015/ai-critic/server/projectinfo"
	serverprojectpull "github.com/xhd2015/ai-critic/server/projectpull"
	"github.com/xhd2015/ai-critic/server/projects"
	"github.com/xhd2015/ai-critic/server/proxy/httpproxy"
	"github.com/xhd2015/ai-critic/server/proxy/portforward"
	pfcloudflare "github.com/xhd2015/ai-critic/server/proxy/portforward/providers/cloudflare"
	pflocaltunnel "github.com/xhd2015/ai-critic/server/proxy/portforward/providers/localtunnel"
	"github.com/xhd2015/ai-critic/server/proxy/proxyconfig"
	"github.com/xhd2015/ai-critic/server/proxy/wsclient"
	"github.com/xhd2015/ai-critic/server/proxy/wsproxy"
	serverqemu "github.com/xhd2015/ai-critic/server/qemu"
	"github.com/xhd2015/ai-critic/server/quicktest"
	"github.com/xhd2015/ai-critic/server/screen"
	"github.com/xhd2015/ai-critic/server/services"
	"github.com/xhd2015/ai-critic/server/settings"
	"github.com/xhd2015/ai-critic/server/sshservers"
	"github.com/xhd2015/ai-critic/server/sshtunnel"
	"github.com/xhd2015/ai-critic/server/startup"
	"github.com/xhd2015/ai-critic/server/subprocess"
	"github.com/xhd2015/ai-critic/server/systemservices"
	"github.com/xhd2015/ai-critic/server/tccgate"
	tcpforward "github.com/xhd2015/ai-critic/server/tcpforward"
	"github.com/xhd2015/ai-critic/server/terminal"
	"github.com/xhd2015/ai-critic/server/textconvert"
	"github.com/xhd2015/ai-critic/server/tmpcred"
	servertoolinfo "github.com/xhd2015/ai-critic/server/toolinfo"
	"github.com/xhd2015/ai-critic/server/tools"
	"github.com/xhd2015/ai-critic/server/tunnel"
	"github.com/xhd2015/ai-critic/server/usage"
	"github.com/xhd2015/ai-critic/server/wrkprojects"
	"github.com/xhd2015/ai-critic/server/zerotier"
	zerotierjump "github.com/xhd2015/ai-critic/server/zerotier/jump"
	"github.com/xhd2015/kool/pkgs/web"
	"github.com/xhd2015/wrk/wrkcli/wrkserver"
)

var distFS embed.FS
var templateHTML string
var quickTestQuitChan chan struct{}
var frontendPort int
var frontendHost string
var projectDir string

func SetProjectDir(dir string) {
	projectDir = dir
}

func GetProjectDir() string {
	return projectDir
}

func SetQuickTestMode(enabled bool) {
	quicktest.SetEnabled(enabled)
	if enabled {
		quickTestQuitChan = make(chan struct{})
	}
}

func SetQuickTestKeep(enabled bool) {
	quicktest.SetKeepEnabled(enabled)
}

func SetFrontendPort(port int) {
	frontendPort = port
}

func SetFrontendHost(host string) {
	frontendHost = host
}

func IsQuickTestMode() bool {
	return quicktest.Enabled()
}

func GetQuickTestQuitChan() <-chan struct{} {
	return quickTestQuitChan
}

func Init(fs embed.FS, tmpl string) {
	distFS = fs
	templateHTML = tmpl
}

func checkPort(port int) bool {
	conn, err := net.DialTimeout("tcp", fmt.Sprintf("localhost:%d", port), 1*time.Second)
	if err != nil {
		return false
	}
	conn.Close()
	return true
}

func EnsureFrontendDevServer(ctx context.Context) (chan struct{}, error) {
	fmt.Println("Frontend dev server (port 5173) not detected. Starting it...")
	cmd := exec.Command("bun", "run", "dev")
	if projectDir != "" {
		cmd.Dir = filepath.Join(projectDir, "ai-critic-react")
	} else {
		cmd.Dir = "ai-critic-react/"
	}
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	err := cmd.Start()
	if err != nil {
		return nil, fmt.Errorf("failed to start frontend dev server: %v", err)
	}

	done := make(chan struct{})
	// Ensure sub-process is killed on context cancellation
	go func() {
		defer close(done)
		<-ctx.Done()
		if cmd.Process != nil {
			fmt.Println("Stopping frontend dev server...")
			// Kill the process group
			cmd.Process.Kill()
		}
	}()

	// Wait for port to be ready
	fmt.Print("Waiting for frontend server...")
	for i := 0; i < 30; i++ {
		if checkPort(5173) {
			fmt.Println(" Ready!")
			return done, nil
		}
		time.Sleep(1 * time.Second)
		fmt.Print(".")
	}
	fmt.Println()
	return nil, fmt.Errorf("frontend server failed to start within timeout")
}

func Serve(port int, dev bool) error {
	// Remove credential leftovers from a previous process before serving:
	// a crash mid-exec must not leave secrets on disk.
	if err := tmpcred.Store.RecoverStale(); err != nil {
		fmt.Printf("warning: tmp credential recovery: %v\n", err)
	}
	// A request cut off by a restart (an upgrade, a crash) never runs its
	// cleanup; a first cache fill can leave hundreds of megabytes in /tmp.
	if removed := gitp2p.CleanStaleBundles(); removed > 0 {
		fmt.Printf("cleaned %d stale gitp2p bundle(s) from %s\n", removed, os.TempDir())
	}

	mux := http.NewServeMux()

	// Wrap with auth middleware - skip login, auth check, setup, credential generate, ping, public key and path-info endpoints
	handler := auth.Middleware(mux, []string{
		"/api/login",
		"/api/auth/check",
		"/api/auth/status",
		"/api/auth/setup",
		"/api/auth/credentials/generate",
		"/ping",
		"/api/encrypt/public-key",
		"/api/tools/path-info",
		"/api/grok/usage",
		"/api/codex/usage",
		"/api/usage/items",
		"/api/debug/log",
		// Tunnel Service register: gated by the client fingerprint header and
		// the signed token in the URL instead of a session cookie.
		"/api/tunnel/register",
	})

	// Wrap with quick-test mode handler if enabled
	if quicktest.Enabled() {
		handler = wrapQuickTestHandler(handler)
	}

	// The write deadline is an idle deadline, not a total one: a streaming response
	// stays alive as long as it writes something (an SSE stream gets a keepalive
	// frame when it is silent), and is given up on only after a whole silent window.
	// A fixed WriteTimeout used to cut any exec or stream at five minutes.
	handler = idlestream.Wrap(handler, idlestream.IdleWriteTimeout, idlestream.KeepaliveInterval)

	server := &http.Server{
		Addr:              fmt.Sprintf(":%d", port),
		ReadHeaderTimeout: 30 * time.Second, // headers only; body reads (chunk upload) must not share a 30s cap
		IdleTimeout:       2 * time.Minute,  // keep-alive connections between requests
		Handler:           handler,
	}

	if dev || frontendPort != 0 {
		// Only auto-start vite when --dev is set AND no explicit --frontend-port
		// If --frontend-port is set, assume vite/frontend is externally managed
		if dev && frontendPort == 0 && !checkPort(5173) {
			// Create context for managing subprocesses
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			// Handle signals to gracefully shutdown subprocesses
			go func() {
				c := make(chan os.Signal, 1)
				signal.Notify(c, os.Interrupt, syscall.SIGTERM)
				<-c
				cancel()

				// wait the dev server to be closed
				if err := server.Close(); err != nil {
					fmt.Printf("Failed to close server: %v\n", err)
				}
			}()

			subProcessDone, err := EnsureFrontendDevServer(ctx)
			if err != nil {
				return err
			}
			if subProcessDone != nil {
				defer func() {
					fmt.Println("Waiting for frontend dev server to be closed...")
					<-subProcessDone
				}()
			}
		}

		err := ProxyDev(mux)
		if err != nil {
			return err
		}
	} else {
		err := Static(mux, StaticOptions{})
		if err != nil {
			return err
		}
	}

	err := RegisterAPI(mux)
	if err != nil {
		return err
	}

	// Files under <DataDir>/downloads, by name and per-file access list. Not
	// under /api: a browser follows a download link without the auth middleware
	// in the way, and the handler applies the server's own rule itself.
	downloads.Register(mux)

	// Loopback event-bus publish listener (hard-fails if port in use when enabled).
	if err := eventbus.StartFromConfig(); err != nil {
		return err
	}

	// Only print tunnel hints in non-quick-test mode
	if !quicktest.Enabled() {
		fmt.Printf("Serving directory preview at http://localhost:%d\n", port)
		printTunnelHints(port)

		if os.Getenv(env.EnvNoOpenBrowser) != "1" {
			go func() {
				time.Sleep(1 * time.Second)
				web.OpenBrowser(fmt.Sprintf("http://localhost:%d", port))
			}()
		}
	} else {
		fmt.Printf("Serving quick-test server at http://localhost:%d\n", port)
	}

	if delay := startup.CoreStartupDelay(); delay > 0 {
		time.Sleep(delay)
	}

	listener, err := net.Listen("tcp", fmt.Sprintf(":%d", port))
	if err != nil {
		return err
	}
	logBootstrapPhase("core_listen", port, "")
	if !quicktest.Enabled() {
		RunCoreStartup()
	}
	logBootstrapPhase("core_ready", port, "")
	if !quicktest.Enabled() {
		go RunExtensionStartup()
	}

	go func() {
		c := make(chan os.Signal, 1)
		signal.Notify(c, os.Interrupt, syscall.SIGTERM)
		sig := <-c
		// Kill agent children immediately so SIGTERM shutdown completes before test/process timeouts.
		agents.Shutdown()
		terminal.Shutdown()
		// Stop screen capture too: an orphaned ffmpeg keeps the screen device
		// busy and starves every later capture attempt.
		screen.Shutdown()
		// SIGTERM from tests expects the process to exit promptly; avoid blocking on extension cleanup.
		if sig == syscall.SIGTERM {
			os.Exit(0)
		}
		ShutdownServer()
	}()

	serverErr := make(chan error, 1)
	go func() {
		serverErr <- server.Serve(listener)
	}()

	// Wait for either server error or shutdown signal
	select {
	case err := <-serverErr:
		return err
	case <-GetQuickTestQuitChan():
		// Quick-test mode: exit after timeout
		fmt.Println("\n[quick-test] Shutting down server...")
		server.Shutdown(context.Background())
		return nil
	case <-WaitForShutdown():
		// Graceful shutdown initiated
		fmt.Println("\nShutdown signal received, stopping server...")

		// Create a timeout for all cleanup operations
		cleanupTimeout := 30 * time.Second
		cleanupDone := make(chan struct{})

		go func() {
			runShutdownCleanup(server, cleanupTimeout)
			close(cleanupDone)
		}()

		return awaitCleanupThenFinish(cleanupDone, cleanupTimeout)
	}
}

// awaitCleanupThenFinish waits for cleanup to finish, force-stopping survivors
// when it times out, and then performs a pending exec restart when one was
// requested. It is the only place the restart exec happens: syscall.Exec never
// returns, so running it anywhere else — or before this point — replaces the
// process image while children are still being stopped and orphans them.
func awaitCleanupThenFinish(cleanupDone <-chan struct{}, cleanupTimeout time.Duration) error {
	select {
	case <-cleanupDone:
		fmt.Println("Graceful shutdown completed within timeout")
	case <-time.After(cleanupTimeout):
		fmt.Printf("Warning: Cleanup timeout (%v) reached, forcing %s\n", cleanupTimeout, shutdownMode)
		// Cleanup was cut short, so children may still be running. Kill them
		// rather than exec over them: an orphan holds its port and the next
		// instance's copy dies on "address already in use".
		forceStopRemainingChildren()
	}

	if shutdownMode == "restart" {
		fmt.Println("Restart mode: proceeding with exec restart")
		// execProcess only returns on failure.
		return performPendingRestart(takePendingRestart())
	}

	fmt.Println("Server shutdown complete")
	return nil
}

// runShutdownCleanup stops every subsystem the server owns, in the order that
// keeps children from outliving their parent.
func runShutdownCleanup(server *http.Server, cleanupTimeout time.Duration) {
	// Stop agent children first — highest priority for orphan cleanup on shutdown.
	fmt.Println("Stopping agents module...")
	agents.Shutdown()
	fmt.Println("Stopping terminal PTY sessions...")
	terminal.Shutdown()
	fmt.Println("Stopping screen capture...")
	screen.Shutdown()

	// Stop all domain health check goroutines
	fmt.Println("Stopping domain health check goroutines...")
	domains.StopAllDomainHealthChecks()

	// Stop unified tunnel health checks
	fmt.Println("Stopping unified tunnel health checks...")
	unified_tunnel.StopGlobalHealthChecks()

	// Stop opencode web server if enabled
	if opencode_exposed.IsWebServerEnabled() {
		fmt.Println("Stopping opencode web server...")
		_, err := opencode_exposed.StopWebServer()
		if err != nil {
			fmt.Printf("Warning: failed to stop opencode web server: %v\n", err)
		}
	}

	// Stop all port forwards (tunnels)
	pfManager := portforward.GetDefaultManager()
	for _, pf := range pfManager.List() {
		fmt.Printf("Stopping port forward for port %d...\n", pf.LocalPort)
		pfManager.Remove(pf.LocalPort)
	}

	// Stop managed services
	fmt.Println("Stopping managed services...")
	services.Shutdown()

	// Stop cron tasks
	fmt.Println("Stopping cron tasks...")
	crontasks.Shutdown()

	// Stop all managed subprocesses
	fmt.Println("Stopping all managed subprocesses...")
	subprocess.GetManager().StopAll()

	// Shutdown HTTP server
	fmt.Println("Shutting down HTTP server...")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
	defer cancel()

	if err := server.Shutdown(shutdownCtx); err != nil {
		fmt.Printf("Server shutdown error: %v\n", err)
	}

	fmt.Println("All cleanup operations completed")
}

// forceStopRemainingChildren kills anything the interrupted cleanup left behind,
// logging each survivor so an incomplete shutdown is visible rather than silent.
func forceStopRemainingChildren() {
	if killed := services.ForceStopAll(); len(killed) > 0 {
		for _, name := range killed {
			fmt.Printf("Warning: killed service %q that outlived cleanup\n", name)
		}
	}
}

func ProxyDev(mux *http.ServeMux) error {
	port := frontendPort
	if port == 0 {
		port = 5173 // default
	}
	host := frontendHost
	if host == "" {
		host = "localhost"
	}
	targetURL, err := url.Parse(fmt.Sprintf("http://%s:%d", host, port))
	if err != nil {
		return fmt.Errorf("invalid proxy target: %v", err)
	}
	proxy := httputil.NewSingleHostReverseProxy(targetURL)

	// Proxy everything else to the frontend dev server
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		r.Host = targetURL.Host
		proxy.ServeHTTP(w, r)
	})
	return nil
}

type StaticOptions struct {
	IndexHtml string // Custom HTML content to serve instead of embedded index.html
}

func Static(mux *http.ServeMux, opts StaticOptions) error {
	// Serve static files from the embedded React build
	reactFileSystem, err := fs.Sub(distFS, "ai-critic-react/dist")
	if err != nil {
		return fmt.Errorf("failed to create react file system: %v", err)
	}

	// Create sub-filesystem for assets
	assetsFileSystem, err := fs.Sub(reactFileSystem, "assets")
	if err != nil {
		return fmt.Errorf("failed to create assets file system: %v", err)
	}

	// Serve React assets from /assets/ path with proper MIME types.
	//
	// Everything under /assets/ carries a content hash in its filename, so it is
	// safe to cache forever, and it is the bulk of a page load — on a direct
	// (non-Cloudflare) connection such as a phone on ZeroTier, gzip takes it from
	// 2.06 MB to ~505 KB.
	mux.HandleFunc("/assets/index.css", func(w http.ResponseWriter, r *http.Request) {
		serveAssetWithPattern(w, r, assetsFileSystem, "index.css", "index-", ".css", "text/css")
	})
	mux.HandleFunc("/assets/index.js", func(w http.ResponseWriter, r *http.Request) {
		serveAssetWithPattern(w, r, assetsFileSystem, "index.js", "index-", ".js", "application/javascript")
	})

	mux.Handle("/assets/", gzipstatic.Immutable(gzipstatic.Handler(
		http.StripPrefix("/assets/", &mimeTypeHandler{http.FileServer(http.FS(assetsFileSystem))}),
	)))
	// Serve React static files from root
	mux.Handle("/ai-critic.svg", gzipstatic.Immutable(gzipstatic.Handler(
		&mimeTypeHandler{http.FileServer(http.FS(reactFileSystem))},
	)))
	// Serve PWA manifest.json
	mux.Handle("/manifest.json", gzipstatic.Handler(
		&mimeTypeHandler{http.FileServer(http.FS(reactFileSystem))},
	))

	// Serve the main HTML page
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")

		// Use custom IndexHtml if provided
		if opts.IndexHtml != "" {
			w.Write([]byte(opts.IndexHtml))
			return
		}

		// Otherwise, serve embedded index.html
		indexFile, err := reactFileSystem.Open("index.html")
		if err != nil {
			http.Error(w, "Failed to load index.html", http.StatusInternalServerError)
			return
		}
		defer indexFile.Close()

		content, err := io.ReadAll(indexFile)
		if err != nil {
			http.Error(w, "Failed to read index.html", http.StatusInternalServerError)
			return
		}

		w.Write(content)
	})
	return nil
}

func RegisterAPI(mux *http.ServeMux) error {
	// Initialize tool resolution: load user extra paths from terminal config
	// so that all subsequent LookPath calls respect them.
	if termCfg, err := terminal.LoadConfig(); err == nil && len(termCfg.ExtraPaths) > 0 {
		tool_resolve.SetUserExtraPaths(termCfg.ExtraPaths)
	}

	// ping
	mux.HandleFunc("/ping", handlePing)

	// auth API (login)
	auth.RegisterAPI(mux)

	// code review API
	registerReviewAPI(mux)

	// terminal API
	terminal.RegisterAPI(mux)
	// Cmd tab API (shared dot-pkgs terminal/cmd engine + http adapter)
	cmdapi.RegisterAPI(mux)
	gitp2p.RegisterAPI(mux)
	proxyconfig.RegisterAPI(mux)

	// port forwarding: register providers and API
	portforward.RegisterDefaultProvider(&pflocaltunnel.Provider{})
	portforward.RegisterDefaultProvider(&pfcloudflare.QuickProvider{})
	portforward.RegisterDefaultProvider(&pfcloudflare.OwnedProvider{})

	// Register cloudflare_tunnel provider from config if available
	if cfg := serverconfig.Get(); cfg != nil {
		for _, provCfg := range cfg.PortForwarding.Providers {
			if !provCfg.IsEnabled() {
				continue
			}
			if provCfg.Type == portforward.ProviderCloudflareTunnel && provCfg.Cloudflare != nil {
				portforward.RegisterDefaultProvider(
					pfcloudflare.NewTunnelProvider(*provCfg.Cloudflare),
				)
			}
		}
	}

	portforward.RegisterAPI(mux)

	// TCP over WebSocket: a local port tunneled through this server to a port it
	// can reach (remote-agent port forward).
	tcpforward.RegisterAPI(mux)

	// Ad-hoc port visits (idle reverse-proxy hop + tunnel)
	visitMgr := portforward.GetDefaultVisitSessionManager()
	visitMgr.RegisterProvider(&pfcloudflare.QuickProvider{})
	visitMgr.RegisterProvider(&pfcloudflare.OwnedProvider{})
	visitMgr.RegisterAPI(mux)

	// WS proxy API (Xray + Cloudflare Tunnel for iPhone access)
	wsproxy.RegisterAPI(mux)
	wsproxy.RegisterInstanceAPI(mux)
	// WS proxy client half: local xray tunnels consumed by this machine.
	wsclient.RegisterAPI(mux)
	go wsclient.BootAutoStart()

	// HTTP proxy API (intranet forward proxy with mandatory Basic auth)
	httpproxy.RegisterAPI(mux)
	go httpproxy.BootAutoStart()

	// OpenClaw gateway API (mocked integration scaffold)
	openclawapi.RegisterAPI(mux)

	// GitHub API
	github.RegisterAPI(mux)

	// Encryption API (public key for frontend)
	encrypt.RegisterAPI(mux)

	// Projects API
	projects.RegisterAPI(mux)

	// Agents API
	agents.RegisterAPI(mux)

	// Agent-run sessions API (remote façade over agentstorage; home from env/default)
	if err := agentrun.RegisterAPI(mux, ""); err != nil {
		return err
	}

	// Custom Agents API
	customagentapi.RegisterCustomAgentsAPI(mux)

	// Checkpoint API
	checkpoint.RegisterAPI(mux)

	// Actions API
	actions.RegisterAPI(mux)

	// SSH Servers API
	sshservers.RegisterAPI(mux)

	// Remote-agent SSH tunnel sessions (WS duplex → AdhocServer)
	sshtunnel.RegisterAPI(mux)

	// Tools diagnostics API
	tools.RegisterAPI(mux)
	// Pod desired state (remote-agent pod): profile probe/patch and user accounts.
	pod.RegisterAPI(mux)
	// Install a locally built binary as a pod user (remote-agent install).
	install.RegisterAPI(mux)
	// Git facts about a checkout (remote-agent project).
	projectinfo.RegisterAPI(mux)

	// Cloudflare settings API
	cloudflareSettings.RegisterAPI(mux)

	// File upload API
	fileupload.RegisterAPI(mux)

	// File transfer inbox API
	filetransfer.RegisterAPI(mux)

	// Exec API (runs arbitrary subprocesses for the remote-agent CLI)
	serverexec.RegisterAPI(mux)

	// Git API (server-side git operations for the remote-agent CLI)
	servergit.RegisterAPI(mux)

	// Project pull-local API (packages dirty remote state for remote-agent CLI)
	serverprojectpull.RegisterAPI(mux)

	// Machine backup/restore API (server HOME dot-files for remote-agent CLI)
	servermachinebackup.RegisterAPI(mux)

	// Machine analyse-files API (full HOME scan for remote-agent CLI)
	servermachineanalyse.RegisterAPI(mux)

	// Info API (remote-agent info tools / os / all)
	servertoolinfo.RegisterAPI(mux)

	// QEMU guest + guest-cloudflared API (remote-agent qemu / qemu.json)
	serverqemu.RegisterAPI(mux)

	// Origin cloudflared backend switch (remote-agent cloudflared use)
	servercloudflared.RegisterAPI(mux)

	// Go mod proxy (remote-agent go mod-proxy; serves cache/download)
	servergomod.RegisterAPI(mux)
	go servergomod.BootAutoStart()

	// Host CPU/disk sampler. Off unless the operator enabled it.
	serverhostmon.RegisterAPI(mux)
	go serverhostmon.Boot()

	// Host systemd units: who really owns a boot-enabled service.
	serverhostsvc.RegisterAPI(mux)

	// Domains API
	domains.RegisterAPI(mux)

	// Settings export/import API
	settings.RegisterAPI(mux)

	// Bookmarks API (app-local tree, plus read-only Chrome via ?source=chrome)
	bookmarks.RegisterAPI(mux)

	// Exposed URLs API
	exposedurls.RegisterAPI(mux)

	// Keep-alive proxy API
	keepalive.RegisterAPI(mux)

	// Logs API
	logs.RegisterAPI(mux)

	// Fake LLM API for mockups
	fakellm.RegisterAPI(mux)

	// Static HTML mockups, served at /mockups/<name>.html for phone review
	mockups.RegisterAPI(mux)

	// Features API
	features.RegisterAPI(mux)

	// Services API
	services.RegisterAPI(mux)

	// Tunnel Service API: signed-URL WebSocket peers + `--tunnel` exec. The
	// register endpoint is exempted from session auth in the middleware skip
	// list above and enforces its fingerprint + token gates itself.
	tunnel.RegisterAPI(mux)

	// ZeroTier Service API: local daemon status, memory-only token unlock,
	// network join/leave and password-gated daemon lifecycle.
	zerotier.RegisterAPI(mux)

	// ZeroTier Jump API: iPhone DoT DNS + SNI proxy config, profiles, CA and
	// diagnostics. It is a separate in-process system service.
	zerotierjump.RegisterAPI(mux)

	// System services: the server's own in-process subsystems, listed next to
	// user services in the GUI and the CLI.
	if err := systemservices.Register(services.GetDefaultManager()); err != nil {
		return fmt.Errorf("register system services: %w", err)
	}

	go zerotierjump.DefaultManager().BootAutoStart()

	// Event bus: main-mux WebSocket subscribe (publish is loopback-only HTTP)
	eventbus.RegisterDefault(mux)

	// Cron tasks API
	crontasks.RegisterAPI(mux)

	// Grok/codex usage and debug log APIs (business plane on main server port)
	usage.RegisterAPI(mux)

	// wrk projects / worktrees API (host-owned base /api/wrk).
	// The project list is served git-free and per-project git state is fetched on
	// demand (server/wrkprojects); worktree create + ops stream through to wrkserver.
	wrkFallback := http.NewServeMux()
	wrkserver.New(wrkserver.Options{}).Register(wrkFallback, "/api/wrk")
	wrkprojects.Register(mux, "/api/wrk", wrkFallback)

	// Local iTerm2 open / inventory / focus / notes (menu bar + switcher; auth required)
	localiterm2.Register(mux, &localiterm2.Handler{})

	// Local skills picker (⌘⇧;); auth required. Tests inject Store.
	localskills.Register(mux, &localskills.Handler{})
	localtemplates.Register(mux, &localtemplates.Handler{})
	localfiles.Register(mux, &localfiles.Handler{})
	localcommands.Register(mux, &localcommands.Handler{})
	localclipboard.Register(mux, &localclipboard.Handler{})
	localadhoc.Register(mux, &localadhoc.Handler{})
	textconvert.Register(mux, &textconvert.Handler{})

	// Screen mirroring + remote control (view the desktop, drive mouse/keyboard)
	screen.RegisterAPI(mux)

	// Browser cast: view and drive a headed Chrome window through browser-agent
	browser.RegisterAPI(mux)

	// Server status API
	RegisterServerStatusAPI(mux)
	serverprocmon.RegisterAPI(mux)
	serverdiskmon.RegisterAPI(mux)
	serverappmon.RegisterAPI(mux)

	// macOS app-data gate (TCC): one status/authorize surface for every spawn
	// site. The watcher probes as this process, which is the responsible process
	// every child inherits, so one grant covers terminal, cron and services.
	tccgate.RegisterAPI(mux)

	// Server config API
	mux.HandleFunc("/api/server/config", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			GetServerConfig(w, r)
		case http.MethodPost:
			SetServerConfig(w, r)
		default:
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		}
	})

	// AI config API
	registerAIConfigAPI(mux)

	// Server config API
	mux.HandleFunc("/api/config", serverconfig.Handler)

	// Build from source API
	registerBuildAPI(mux)

	// Cursor Web API
	cursorweb.RegisterRoutes(mux)

	// Graceful shutdown endpoint
	mux.HandleFunc("/api/shutdown", shutdownHandler)

	// Exec restart endpoint - replaces process without changing PID
	mux.HandleFunc("/api/server/exec-restart", handleExecRestart)

	// Quick-test only endpoint for instant exec restart
	if quicktest.Enabled() {
		mux.HandleFunc("/api/quick-test/exec-restart", handleQuickTestExecRestart)
		// Register all quick-test specific APIs
		quicktest.RegisterQuickTestAPI(mux)
		// Register the autostart callback so it can be triggered manually in quick-test mode
		quicktest.AutostartCallback = func() {
			opencode_exposed.AutoStartWebServer()
		}
	}

	return nil
}

// printTunnelHints prints commands to expose the server via temporary tunnels.
func printTunnelHints(port int) {
	fmt.Println()
	fmt.Println("To expose this server to the internet via a temporary tunnel:")
	fmt.Println()

	// Option 1: Cloudflare
	fmt.Println("  # Option 1: Cloudflare Quick Tunnel")
	if hint := tools.GetInstallHint("cloudflared"); hint != "" {
		fmt.Printf("  # Install: %s\n", hint)
	}
	fmt.Printf("  cloudflared tunnel --url http://localhost:%d\n", port)
	fmt.Println()

	// Option 2: localtunnel
	fmt.Println("  # Option 2: localtunnel")
	if hint := tools.GetInstallHint("node"); hint != "" {
		fmt.Printf("  # Install Node.js: %s\n", hint)
	}
	fmt.Printf("  npx localtunnel --port %d\n", port)
	fmt.Println()
}

func handlePing(w http.ResponseWriter, r *http.Request) {
	w.Write([]byte("pong"))
}

func wrapQuickTestHandler(next http.Handler) http.Handler {
	if quicktest.KeepEnabled() {
		return next
	}

	var (
		mu      sync.Mutex
		timer   *time.Timer
		timeout = 10 * time.Minute
	)

	resetTimer := func() {
		mu.Lock()
		defer mu.Unlock()
		if timer != nil {
			timer.Stop()
		}
		timer = time.AfterFunc(timeout, func() {
			fmt.Println("[quick-test] No requests for 10 minutes, shutting down...")
			if quickTestQuitChan != nil {
				close(quickTestQuitChan)
			}
		})
	}

	resetTimer()

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resetTimer()
		next.ServeHTTP(w, r)
	})
}

// mimeTypeHandler wraps an http.Handler and sets proper MIME types
type mimeTypeHandler struct {
	handler http.Handler
}

func (h *mimeTypeHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Set MIME type based on file extension
	ext := filepath.Ext(r.URL.Path)
	switch ext {
	case ".css":
		w.Header().Set("Content-Type", "text/css")
	case ".js":
		w.Header().Set("Content-Type", "application/javascript")
	case ".svg":
		w.Header().Set("Content-Type", "image/svg+xml")
	default:
		// Use Go's built-in MIME type detection for other files
		if mimeType := mime.TypeByExtension(ext); mimeType != "" {
			w.Header().Set("Content-Type", mimeType)
		}
	}

	// Call the wrapped handler
	h.handler.ServeHTTP(w, r)
}

// serveAssetWithPattern finds and serves the first available file matching the given exact match or prefix and suffix
func serveAssetWithPattern(w http.ResponseWriter, r *http.Request, assetsFS fs.FS, exactMatch, prefix, suffix, contentType string) {
	// First try exact match
	if _, err := fs.Stat(assetsFS, exactMatch); err == nil {
		serveAssetFile(w, r, assetsFS, exactMatch, contentType)
		return
	}

	// Then try pattern matching with prefix and suffix
	entries, err := fs.ReadDir(assetsFS, ".")
	if err != nil {
		http.NotFound(w, r)
		return
	}

	for _, entry := range entries {
		if !entry.IsDir() && strings.HasPrefix(entry.Name(), prefix) && strings.HasSuffix(entry.Name(), suffix) {
			serveAssetFile(w, r, assetsFS, entry.Name(), contentType)
			return
		}
	}

	// No matching file found
	http.NotFound(w, r)
}

// serveAssetFile serves a specific file from the assets filesystem
func serveAssetFile(w http.ResponseWriter, r *http.Request, assetsFS fs.FS, filename string, contentType string) {
	file, err := assetsFS.Open(filename)
	if err != nil {
		http.Error(w, "Failed to open asset file", http.StatusInternalServerError)
		return
	}
	defer file.Close()

	content, err := io.ReadAll(file)
	if err != nil {
		http.Error(w, "Failed to read asset file", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", contentType)
	w.Write(content)
}

// checkPortAvailable checks if a port is available
func checkPortAvailable(port int) bool {
	ln, err := net.Listen("tcp", fmt.Sprintf(":%d", port))
	if err != nil {
		return false
	}
	ln.Close()
	return true
}

// FindAvailablePort finds a port starting from startPort
func FindAvailablePort(startPort int, maxAttempts int) (int, error) {
	for i := 0; i < maxAttempts; i++ {
		port := startPort + i
		if checkPortAvailable(port) {
			return port, nil
		}
	}
	return 0, fmt.Errorf("no available port found")
}

// ---- Build from Source API ----

// registerBuildAPI registers the build endpoints in the main server.
// These endpoints run in the main server (not the keep-alive daemon) to ensure
// proper environment setup with all PATH additions from tool_resolve.
func registerBuildAPI(mux *http.ServeMux) {
	mux.HandleFunc("/api/build/buildable-projects", handleBuildableProjectsMain)
	mux.HandleFunc("/api/build/next-binary-target", handleNextBinaryTargetMain)
	mux.HandleFunc("/api/build/build-next", handleBuildNextMain)
}

// buildableProject represents a project that can be built
type buildableProject struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Dir            string `json:"dir"`
	HasGoMod       bool   `json:"has_go_mod"`
	HasBuildScript bool   `json:"has_build_script"`
}

// findBuildableProjects scans all projects and finds those that can be built.
// Also checks the server-configured project directory.
func findBuildableProjects() ([]buildableProject, error) {
	var buildable []buildableProject
	seenDirs := make(map[string]bool)

	// First, check the server-configured project directory
	serverProjectDir := GetEffectiveProjectDir()
	if serverProjectDir != "" {
		if project := checkBuildableProject(serverProjectDir, "server", "Server Project"); project != nil {
			buildable = append(buildable, *project)
			seenDirs[serverProjectDir] = true
		}
	}

	// Then check projects from projects.json
	projectsFile := serverconfig.ProjectsFile
	data, err := os.ReadFile(projectsFile)
	if err != nil {
		if os.IsNotExist(err) {
			return buildable, nil
		}
		return nil, err
	}

	var projects []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
		Dir  string `json:"dir"`
	}
	if err := json.Unmarshal(data, &projects); err != nil {
		return nil, err
	}

	for _, p := range projects {
		if p.Dir == "" || seenDirs[p.Dir] {
			continue
		}

		if project := checkBuildableProject(p.Dir, p.ID, p.Name); project != nil {
			buildable = append(buildable, *project)
			seenDirs[p.Dir] = true
		}
	}

	return buildable, nil
}

// checkBuildableProject checks if a directory is a buildable project.
// Returns nil if not buildable.
func checkBuildableProject(dir, id, name string) *buildableProject {
	// Check if directory exists
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return nil
	}

	// Check for go.mod
	hasGoMod := false
	if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
		hasGoMod = true
	}

	// Check for build script
	hasBuildScript := false
	buildScriptPath := filepath.Join(dir, "script", "server", "build", "for-linux-amd64")
	if _, err := os.Stat(buildScriptPath); err == nil {
		hasBuildScript = true
	}

	if hasGoMod && hasBuildScript {
		return &buildableProject{
			ID:             id,
			Name:           name,
			Dir:            dir,
			HasGoMod:       true,
			HasBuildScript: true,
		}
	}

	return nil
}

// handleBuildableProjectsMain returns the list of projects that can be built from source.
func handleBuildableProjectsMain(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	buildable, err := findBuildableProjects()
	if err != nil {
		http.Error(w, fmt.Sprintf("failed to find buildable projects: %v", err), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(buildable)
}

// handleNextBinaryTargetMain returns the path that should receive the next
// server binary upload.
func handleNextBinaryTargetMain(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	target, err := nextBinaryTarget()
	if err != nil {
		http.Error(w, fmt.Sprintf("failed to derive next binary target: %v", err), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(target)
}

// handleBuildNextMain builds the next binary from a project source with SSE streaming.
// This runs in the main server to ensure proper environment with PATH additions.
func handleBuildNextMain(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Parse request
	var req struct {
		ProjectID string `json:"project_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, fmt.Sprintf("invalid request body: %v", err), http.StatusBadRequest)
		return
	}

	// Find buildable projects
	buildable, err := findBuildableProjects()
	if err != nil {
		http.Error(w, fmt.Sprintf("failed to find buildable projects: %v", err), http.StatusInternalServerError)
		return
	}

	// Find the requested project or use the first available
	var project *buildableProject
	if req.ProjectID != "" {
		for i := range buildable {
			if buildable[i].ID == req.ProjectID {
				project = &buildable[i]
				break
			}
		}
	} else if len(buildable) > 0 {
		project = &buildable[0]
	}

	if project == nil {
		http.Error(w, "no buildable project found", http.StatusBadRequest)
		return
	}

	target, err := nextBinaryTarget()
	if err != nil {
		http.Error(w, fmt.Sprintf("failed to derive next binary target: %v", err), http.StatusInternalServerError)
		return
	}
	destPath := target.BinaryPath

	// Create SSE writer
	sw := sse.NewWriter(w)
	if sw == nil {
		http.Error(w, "streaming not supported", http.StatusInternalServerError)
		return
	}

	// Log build start
	sw.SendLog(fmt.Sprintf("Building next binary (v%d) from project %s...", target.Version, project.Name))
	sw.SendLog(fmt.Sprintf("Target: %s", destPath))

	// Create destination directory if needed
	if err := os.MkdirAll(filepath.Dir(destPath), 0755); err != nil {
		sw.SendError(fmt.Sprintf("Failed to create destination directory: %v", err))
		return
	}

	// Run build script using go run to ensure environment variables are inherited
	// Use the proper environment with all PATH additions
	cmd := exec.Command("go", "run", "./script/server/build/for-linux-amd64", "-o", destPath)
	cmd.Dir = project.Dir
	// Set up environment with all extra paths (same as terminal)
	cmd.Env = append(os.Environ(), "TERM=xterm-256color")
	cmd.Env = tool_resolve.AppendExtraPaths(cmd.Env)

	err = sw.StreamCmd(cmd)
	if err != nil {
		sw.SendError(fmt.Sprintf("Build failed: %v", err))
		return
	}

	// Make binary executable
	if err := os.Chmod(destPath, 0755); err != nil {
		sw.SendError(fmt.Sprintf("Failed to chmod binary: %v", err))
		return
	}

	// Get file size
	info, err := os.Stat(destPath)
	if err != nil {
		sw.SendError(fmt.Sprintf("Failed to stat binary: %v", err))
		return
	}

	// Log success
	sw.SendLog(fmt.Sprintf("Build successful: %s (%d bytes)", destPath, info.Size()))

	// Send done event with result data
	sw.SendDone(map[string]string{
		"success":      "true",
		"message":      fmt.Sprintf("Built %s (%s) v%d", target.BinaryName, project.Name, target.Version),
		"binary_path":  destPath,
		"binary_name":  target.BinaryName,
		"version":      strconv.Itoa(target.Version),
		"size":         strconv.FormatInt(info.Size(), 10),
		"project_name": project.Name,
	})
}

type nextBinaryTargetInfo struct {
	BinaryPath   string `json:"binary_path"`
	BinaryName   string `json:"binary_name"`
	Version      int    `json:"version"`
	BaseName     string `json:"base_name"`
	Directory    string `json:"directory"`
	CurrentPath  string `json:"current_path"`
	CurrentName  string `json:"current_name"`
	CurrentVer   int    `json:"current_version"`
	PreviousHigh int    `json:"previous_highest_version"`
}

func nextBinaryTarget() (*nextBinaryTargetInfo, error) {
	binPath, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("get executable path: %w", err)
	}
	return nextBinaryTargetForPath(binPath)
}

func nextBinaryTargetForPath(currentBin string) (*nextBinaryTargetInfo, error) {
	baseName, currentVer := parseBinVersion(filepath.Base(currentBin))
	dir := filepath.Dir(currentBin)
	highestVer := currentVer

	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read binary directory: %w", err)
	}

	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		base, ver := parseBinVersion(entry.Name())
		if base == baseName && ver > highestVer {
			highestVer = ver
		}
	}

	nextVersion := highestVer + 1
	newName := fmt.Sprintf("%s-v%d", baseName, nextVersion)
	return &nextBinaryTargetInfo{
		BinaryPath:   filepath.Join(dir, newName),
		BinaryName:   newName,
		Version:      nextVersion,
		BaseName:     baseName,
		Directory:    dir,
		CurrentPath:  currentBin,
		CurrentName:  filepath.Base(currentBin),
		CurrentVer:   currentVer,
		PreviousHigh: highestVer,
	}, nil
}

// parseBinVersion extracts the base name and version from a binary path.
func parseBinVersion(binPath string) (baseName string, version int) {
	name := filepath.Base(binPath)

	// Match -vN suffix
	if idx := strings.LastIndex(name, "-v"); idx != -1 && idx < len(name)-2 {
		versionStr := name[idx+2:]
		if v, err := strconv.Atoi(versionStr); err == nil {
			return name[:idx], v
		}
	}

	return name, 0
}

// handleExecRestart handles exec restart of the main server process
// It replaces the current process with a new binary using syscall.Exec
// This preserves the PID while updating the binary
func handleExecRestart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Get SSE writer for streaming progress
	sw := sse.NewWriter(w)
	if sw == nil {
		http.Error(w, "Streaming not supported", http.StatusInternalServerError)
		return
	}

	sw.SendLog("Starting exec restart...")

	// Get current executable path
	currentBin, err := os.Executable()
	if err != nil {
		sw.SendError(fmt.Sprintf("Failed to get current executable: %v", err))
		sw.SendDone(map[string]string{"success": "false"})
		return
	}
	sw.SendLog(fmt.Sprintf("Current binary: %s", currentBin))

	// Find newer binary if available
	newerBin := findNewerBinary(currentBin)
	if newerBin == "" {
		sw.SendLog("No newer binary found, using current binary")
		newerBin = currentBin
	} else {
		sw.SendLog(fmt.Sprintf("Found newer binary: %s", newerBin))
	}

	// Get working directory
	workDir, err := os.Getwd()
	if err != nil {
		sw.SendError(fmt.Sprintf("Failed to get working directory: %v", err))
		sw.SendDone(map[string]string{"success": "false"})
		return
	}
	sw.SendLog(fmt.Sprintf("Working directory: %s", workDir))

	// Get current arguments
	args := os.Args
	sw.SendLog(fmt.Sprintf("Arguments: %v", args))

	// Ensure binary is executable
	if err := os.Chmod(newerBin, 0755); err != nil {
		sw.SendError(fmt.Sprintf("Failed to make binary executable: %v", err))
		sw.SendDone(map[string]string{"success": "false"})
		return
	}

	sw.SendLog("Preparing to exec...")

	// Set shutdown mode to restart so the shutdown flow knows to proceed with exec
	SetShutdownMode("restart")

	// Record what to run. The shutdown cleanup owner performs the exec once
	// cleanup finishes; execing here would replace the process image while
	// children are still being stopped and orphan them.
	plan := setPendingRestart(newerBin)

	// Trigger graceful shutdown first
	sw.SendLog("Initiating graceful shutdown (30s max)...")
	ShutdownServer()

	sw.SendDone(map[string]string{
		"success":   "true",
		"message":   "Server restarting via exec",
		"binary":    newerBin,
		"directory": workDir,
	})

	// Flush to ensure client receives the done event
	if flusher, ok := w.(http.Flusher); ok {
		flusher.Flush()
	}

	// Release the exec only after this response is written, so the caller sees
	// the restart acknowledgement before the process is replaced.
	close(plan.released)
}

// findNewerBinary looks for a newer version of the binary (e.g., binary-v2 when current is binary-v1)
// Returns empty string if no newer binary found
func findNewerBinary(currentBin string) string {
	// Get current version
	baseName, currentVer := parseBinVersion(filepath.Base(currentBin))
	dir := filepath.Dir(currentBin)

	// Look for higher versions
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}

	var newestBin string
	highestVer := currentVer

	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		base, ver := parseBinVersion(name)
		if base == baseName && ver > highestVer {
			highestVer = ver
			newestBin = filepath.Join(dir, name)
		}
	}

	return newestBin
}

// handleQuickTestExecRestart handles instant exec restart for quick-test mode.
// Unlike the regular exec-restart, this does not wait for graceful shutdown.
// It performs immediate syscall.Exec with the provided binary path.
func handleQuickTestExecRestart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	if !quicktest.Enabled() {
		http.Error(w, "Endpoint only available in quick-test mode", http.StatusForbidden)
		return
	}

	binaryPath := r.URL.Query().Get("binary")
	if binaryPath == "" {
		http.Error(w, "Missing 'binary' query parameter", http.StatusBadRequest)
		return
	}

	absPath, err := filepath.Abs(binaryPath)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to resolve binary path: %v", err), http.StatusBadRequest)
		return
	}

	info, err := os.Stat(absPath)
	if err != nil {
		http.Error(w, fmt.Sprintf("Binary not found: %v", err), http.StatusBadRequest)
		return
	}
	if info.IsDir() {
		http.Error(w, "Binary path is a directory", http.StatusBadRequest)
		return
	}

	if err := os.Chmod(absPath, 0755); err != nil {
		http.Error(w, fmt.Sprintf("Failed to make binary executable: %v", err), http.StatusInternalServerError)
		return
	}

	SetShutdownMode("restart")

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{
		"status":  "restarting",
		"message": "Server will exec restart immediately",
		"binary":  absPath,
	})

	if flusher, ok := w.(http.Flusher); ok {
		flusher.Flush()
	}

	time.Sleep(100 * time.Millisecond)

	ShutdownServer()

	time.Sleep(200 * time.Millisecond)

	err = syscall.Exec(absPath, os.Args, os.Environ())
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: syscall.Exec failed: %v\n", err)
	}
}

// shutdownHandler handles graceful shutdown of the server
func shutdownHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Start shutdown in background
	go func() {
		// Give HTTP response time to be sent
		time.Sleep(2 * time.Second)
		// Trigger graceful shutdown
		ShutdownServer()
	}()

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{
		"status":    "shutting_down",
		"message":   "Server will shutdown in 2 seconds",
		"timestamp": time.Now().Format(time.RFC3339),
	})
}

// globalShutdownChan is used to signal server shutdown
var globalShutdownChan = make(chan struct{})

// shutdownMode tracks whether the server is shutting down or restarting
var shutdownMode string // "" = shutdown, "restart" = restart via exec

// SetShutdownMode sets the shutdown mode
func SetShutdownMode(mode string) {
	shutdownMode = mode
}

// restartPlan is a pending exec restart. The HTTP handler records it and returns;
// the shutdown cleanup owner performs the exec once cleanup has finished, so a
// restart can never replace the process image while children are still being
// stopped.
type restartPlan struct {
	bin string
	// released is closed by the handler once its response is written, so the
	// exec does not cut off the stream that told the caller a restart is coming.
	released chan struct{}
}

var (
	pendingRestartMu sync.Mutex
	pendingRestart   *restartPlan
)

// setPendingRestart records the binary the next exec restart should run.
func setPendingRestart(bin string) *restartPlan {
	plan := &restartPlan{bin: bin, released: make(chan struct{})}
	pendingRestartMu.Lock()
	pendingRestart = plan
	pendingRestartMu.Unlock()
	return plan
}

// takePendingRestart returns and clears the pending restart plan.
func takePendingRestart() *restartPlan {
	pendingRestartMu.Lock()
	defer pendingRestartMu.Unlock()
	plan := pendingRestart
	pendingRestart = nil
	return plan
}

// execProcess replaces the current process image. Injected so tests can assert
// when the restart exec happens relative to cleanup.
var execProcess = func(bin string, argv []string, env []string) error {
	return syscall.Exec(bin, argv, env)
}

// restartReleaseGrace bounds how long the exec waits for the handler to finish
// writing its response, so a vanished client cannot wedge a restart.
const restartReleaseGrace = 2 * time.Second

// performPendingRestart execs the pending binary. It must only be called by the
// shutdown cleanup owner, after cleanup has completed: syscall.Exec never
// returns, so anything still running (including children mid-stop) dies with
// the old image and is orphaned.
func performPendingRestart(plan *restartPlan) error {
	if plan == nil {
		return fmt.Errorf("restart requested but no binary was recorded")
	}
	select {
	case <-plan.released:
	case <-time.After(restartReleaseGrace):
		fmt.Printf("Warning: restart response not released within %v, proceeding with exec\n", restartReleaseGrace)
	}
	fmt.Printf("Restart mode: exec %s\n", plan.bin)
	return execProcess(plan.bin, os.Args, os.Environ())
}

// ShutdownServer initiates server shutdown. It is idempotent: shutdown can be
// requested from several places at once (CLI, GUI, signal), and a second close
// of the shutdown channel would panic.
func ShutdownServer() {
	shutdownMu.Lock()
	defer shutdownMu.Unlock()
	if shutdownRequested {
		return
	}
	shutdownRequested = true
	eventbus.StopPublishServer()
	close(globalShutdownChan)
}

var (
	shutdownMu        sync.Mutex
	shutdownRequested bool
)

// WaitForShutdown returns a channel that will be closed when shutdown is requested
func WaitForShutdown() <-chan struct{} {
	return globalShutdownChan
}
