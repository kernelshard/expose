package cli

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/kernelshard/expose/internal/config"
	"github.com/kernelshard/expose/internal/provider"
	"github.com/kernelshard/expose/internal/tunnel"
)

// tunnelCmd represents the tunnel command
func newTunnelCmd() *cobra.Command {
	//Use:   "tunnel",
	//Short: "Start a tunnel to expose local server",
	//RunE:  runTunnelCmd,
	cmd := &cobra.Command{
		Use:          "tunnel [port]",
		Aliases:      []string{"http"},
		Short:        "Expose local server via tunnel",
		Args:         cobra.MaximumNArgs(1),
		SilenceUsage: true,
		RunE:         runTunnelCmd,
	}

	// Define flags
	// provider flag to specify provider e.g. expose tunnel --provider cloudflare
	cmd.Flags().StringP("provider", "P", "localhostrun", "Tunnel provider: localhostrun (default), cloudflare, selfhosted, localtunnel (legacy/degraded)")

	// port flag to specify local port e.g. expose tunnel --port 8080
	cmd.Flags().IntP("port", "p", 0, "Local port to expose (overrides config)")

	// server flag for self-hosted provider. auto-selects selfhosted provider if set.
	cmd.Flags().StringP("server", "s", "", "Self-hosted server address (e.g. tunnel.mysite.com:7890)")

	// subdomain flag for custom subdomain request
	cmd.Flags().StringP("subdomain", "d", "", "Request a custom subdomain (e.g. --subdomain my-app)")

	// token flag for self-hosted server auth
	cmd.Flags().StringP("token", "t", "", "Auth token for self-hosted server (or EXPOSE_SERVER_TOKEN env)")

	return cmd
}

// resolvePort determines the local port from flags, positional arguments, or configuration.
func resolvePort(cmd *cobra.Command, args []string) (int, error) {
	var port int

	// 1. Try to load config if .expose.yml exists
	cfg, err := config.Load("")
	if err == nil {
		port = cfg.Port
	} else if !errors.Is(err, os.ErrNotExist) {
		return 0, fmt.Errorf("error loading config: %w", err)
	}

	// 2. Override with positional argument if provided (e.g. "expose tunnel 8080")
	if len(args) > 0 {
		posPort, err := strconv.Atoi(args[0])
		if err != nil {
			return 0, fmt.Errorf("invalid port argument %q: must be a number", args[0])
		}
		port = posPort
	}

	// 3. Override with flag if provided (e.g. "-p 9000")
	flagPort, err := cmd.Flags().GetInt("port")
	if err != nil {
		return 0, fmt.Errorf("invalid port flag: %w", err)
	}
	if flagPort != 0 {
		port = flagPort
	}

	// 4. Fallback default if still not set
	if port == 0 {
		port = 3000
	}

	if port <= 0 || port > 65535 {
		return 0, fmt.Errorf("invalid port %d (must be 1-65535)", port)
	}

	return port, nil
}

// resolveServerAddr returns the self-hosted server address from the --server flag,
// falling back to the "server" key in .expose.yml when the flag is not given.
// A missing config file is not an error; a malformed or unreadable one is.
func resolveServerAddr(cmd *cobra.Command) (string, error) {
	serverAddr, _ := cmd.Flags().GetString("server")
	if serverAddr != "" {
		return serverAddr, nil
	}

	cfg, err := config.Load("")
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", fmt.Errorf("error loading config: %w", err)
	}
	return cfg.Server, nil
}

// runTunnelCmd represents the 'tunnel' command in the CLI application.
func runTunnelCmd(cmd *cobra.Command, args []string) error {
	port, err := resolvePort(cmd, args)
	if err != nil {
		return err
	}

	// use provider flag shorthand -P to select provider
	providerName, err := cmd.Flags().GetString("provider")
	if err != nil {
		return fmt.Errorf("invalid provider flag: %w", err)
	}

	// Build the provider here (separation of concerns)
	// If --server is set, auto-select selfhosted provider
	serverAddr, err := resolveServerAddr(cmd)
	if err != nil {
		return err
	}
	if serverAddr != "" {
		providerName = "selfhosted"
	}

	subdomain, _ := cmd.Flags().GetString("subdomain")
	token, _ := cmd.Flags().GetString("token")
	if token == "" {
		token = os.Getenv("EXPOSE_SERVER_TOKEN")
	}

	var svc *tunnel.Service
	switch strings.ToLower(providerName) {
	case "cloudflare":
		svc = tunnel.NewService(provider.NewCloudFlare())
	case "selfhosted":
		svc = tunnel.NewService(provider.NewSelfHosted(serverAddr, subdomain).WithToken(token))
	case "localtunnel", "lt":
		svc = tunnel.NewService(provider.NewLocalTunnel(nil))
	case "localhostrun", "lhr":
		fallthrough
	default:
		svc = tunnel.NewService(provider.NewLocalhostRun())
	}

	return runTunnel(port, svc)
}

// runTunnel starts the tunnel service and waits for shutdown.
func runTunnel(port int, svc *tunnel.Service) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	return runTunnelWithContext(ctx, port, svc)
}

func runTunnelWithContext(ctx context.Context, port int, svc *tunnel.Service) error {
	// - Start  tunnel in background
	errChan := make(chan error, 1)
	go func() {
		errChan <- svc.Start(ctx, port)
	}()

	// wait for ready or startup failure
	select {
	case err := <-errChan:
		if err != nil {
			return err
		}
	case <-ctx.Done():
		return ctx.Err()
	}

	appStatus := "Ready"
	// if local port is not listening, start watching for it and update status when it comes online
	if !isPortListening(port) {
		appStatus = "Waiting for local app to start..."
		// keep watching for port and update status when it comes online so user can see it in cli
		go watchLocalPort(ctx, port)
	}
	// Show info
	fmt.Printf("🚀 Tunnel[%s] started for localhost:%d\n", svc.ProviderName(), port)
	fmt.Printf("✓ Public URL: %s\n", svc.PublicURL())
	fmt.Printf("✓ Forwarding to: http://localhost:%d (%s)\n", port, appStatus)
	fmt.Printf("✓ Provider: %s\n", svc.ProviderName())
	fmt.Println("Press Ctrl+C to stop")

	// - Wait for shutdown
	<-ctx.Done()
	fmt.Println("\n\nShutting down...")

	// - Cleanup
	if err := svc.Close(); err != nil {
		return fmt.Errorf("close failed %w", err)
	}

	fmt.Println("✓ Tunnel closed")
	return nil
}

// isPortListening performs a quick check to see if a local service is accepting connections.
func isPortListening(port int) bool {
	conn, err := net.DialTimeout("tcp", fmt.Sprintf("localhost:%d", port), 200*time.Millisecond)
	if err != nil {
		return false
	}
	conn.Close()
	return true
}

// watchLocalPort polls in the background until the local app comes online
// watchLocalPort polls in the background until the local app comes online.
func watchLocalPort(ctx context.Context, port int) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if isPortListening(port) {
				fmt.Printf("\n✓ Connected to localhost:%d\n", port)
				return
			}
		}
	}
}
