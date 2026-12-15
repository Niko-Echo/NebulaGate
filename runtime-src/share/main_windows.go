package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
	"tailscale.com/ipn"
	"tailscale.com/logtail"
	"tailscale.com/tsnet"
)

var loginURL = regexp.MustCompile(`^https://login\.tailscale\.com/a/[A-Za-z0-9_-]+$`)

func main() {
	hostname := flag.String("hostname", "launcher-share", "Tailscale node name")
	port := flag.Int("gateway-port", defaultGatewayPort, "local launcher gateway port")
	managed := flag.Bool("managed", false, "use the launcher control and status pipes")
	private := flag.Bool("private-authorization", false, "send authorization over the managed stdout pipe")
	flag.Parse()
	if flag.NArg() != 0 || *port < 1 || *port > 65535 || *hostname == "" {
		fmt.Fprintln(os.Stderr, "Supply a nonempty hostname and a gateway port in 1–65535.")
		os.Exit(2)
	}
	if *private {
		info, err := os.Stdout.Stat()
		if !*managed || err != nil || info.Mode()&os.ModeNamedPipe == 0 {
			fmt.Fprintln(os.Stderr, "Private authorization requires a managed stdout pipe.")
			os.Exit(2)
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if *managed {
		// Do not start tsnet until the supervisor has assigned this process to its job.
		var start [1]byte
		if _, err := io.ReadFull(os.Stdin, start[:]); err != nil || start[0] != 'S' {
			return
		}
		go func() {
			io.Copy(io.Discard, os.Stdin)
			stop()
		}()
	}
	if err := run(ctx, *hostname, *port, *managed, *private); err != nil {
		if *managed {
			emitStatus("failed", "")
		}
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func emitStatus(phase, url string) {
	json.NewEncoder(os.Stdout).Encode(struct {
		Phase string `json:"phase"`
		URL   string `json:"url,omitempty"`
	}{phase, url})
}

func run(ctx context.Context, hostname string, port int, managed, private bool) error {
	for _, name := range []string{"TS_AUTHKEY", "TS_AUTH_KEY", "TS_CLIENT_SECRET", "TS_CLIENT_ID", "TSNET_FORCE_LOGIN"} {
		if os.Getenv(name) != "" {
			return fmt.Errorf("clear %s before starting interactive authorization", name)
		}
	}
	var console *os.File
	if !private {
		var err error
		console, err = os.OpenFile("CONOUT$", os.O_WRONLY, 0)
		if err != nil {
			return errors.New("run the share in a Windows console for interactive authorization")
		}
		defer console.Close()
	}

	dir, lock, err := openState()
	if err != nil {
		return fmt.Errorf("cannot open private Tailscale state: %w", err)
	}
	defer windows.CloseHandle(lock)

	// Keep the authorization prompt out of diagnostic logs.
	logtail.Disable()
	log.SetOutput(io.Discard)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var promptMu sync.Mutex
	acceptPrompt := true
	invalidPrompt := false
	var lastURL string
	node := &tsnet.Server{
		Dir:        dir,
		Hostname:   hostname,
		ControlURL: ipn.DefaultControlURL,
		Logf:       func(string, ...any) {},
		UserLogf: func(format string, args ...any) {
			// v1.98.0 emits the official login URL through this callback.
			if format != "To start this tsnet server, restart with TS_AUTHKEY set, or go to: %s" || len(args) != 1 {
				return
			}
			promptMu.Lock()
			defer promptMu.Unlock()
			url, ok := args[0].(string)
			if !acceptPrompt || !ok || url == "" || url == lastURL {
				return
			}
			if private && (len(url) > 2048 || !loginURL.MatchString(url)) {
				acceptPrompt, invalidPrompt = false, true
				cancel()
				return
			}
			if managed && lastURL == "" {
				emitStatus("awaiting_authorization", "")
			}
			if private {
				json.NewEncoder(os.Stdout).Encode(map[string]string{"authorization": url})
			} else {
				fmt.Fprintf(console, "Authorize this node in your browser: %s\r\n", url)
			}
			lastURL = url
		},
	}
	defer node.Close()

	status, err := node.Up(ctx)
	promptMu.Lock()
	acceptPrompt = false
	lastURL = ""
	badURL := invalidPrompt
	promptMu.Unlock()
	if badURL {
		return errors.New("Tailscale returned an invalid authorization URL")
	}
	if ctx.Err() != nil {
		return nil
	}
	if err != nil {
		return errors.New("Tailscale startup failed; check connectivity and node authorization")
	}
	if status.CurrentTailnet == nil || !status.CurrentTailnet.MagicDNSEnabled || len(status.CertDomains) == 0 {
		return errors.New("tailnet MagicDNS and HTTPS certificates must be enabled")
	}
	local, err := node.LocalClient()
	if err != nil {
		return errors.New("cannot initialize the Tailscale certificate client")
	}
	// This is the tailnet listener and certificate source used by ListenTLS.
	// Using Listen directly avoids ListenTLS's second Up with a background context.
	listener, err := node.Listen("tcp", ":443")
	if err != nil {
		return errors.New("cannot listen on tailnet TCP port 443")
	}
	defer listener.Close()

	server := &http.Server{
		Handler:                      gatewayProxy(port),
		DisableGeneralOptionsHandler: true,
		ReadHeaderTimeout:            10 * time.Second,
		IdleTimeout:                  2 * time.Minute,
		ErrorLog:                     log.New(io.Discard, "", 0),
	}
	tlsListener := tls.NewListener(listener, &tls.Config{
		GetCertificate: local.GetCertificate,
		MinVersion:     tls.VersionTLS12,
	})
	done := make(chan error, 1)
	go func() { done <- server.Serve(tlsListener) }()
	url := fmt.Sprintf("https://%s/v1", status.CertDomains[0])
	if managed {
		emitStatus("running", url)
	} else {
		fmt.Printf("Share API: %s\n", url)
	}
	select {
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdown); err != nil {
			server.Close()
		}
		<-done
		return nil
	case err := <-done:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return errors.New("tailnet HTTPS listener stopped unexpectedly")
	}
}
