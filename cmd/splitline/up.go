package main

import (
	"context"
	"crypto/tls"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"sync"
	"syscall"

	"github.com/RudraBhungaliya/SplitLine/internal/config"
	"github.com/RudraBhungaliya/SplitLine/internal/proxy"
	"github.com/RudraBhungaliya/SplitLine/internal/tlsutil"
	"github.com/spf13/cobra"
)

func newUpCmd() *cobra.Command {
	var path string
	cmd := &cobra.Command{
		Use:   "up",
		Short: "Start the proxy",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			// After the first signal starts the shutdown, a second one kills.
			context.AfterFunc(ctx, stop)
			return up(ctx, path)
		},
	}
	cmd.Flags().StringVarP(&path, "config", "c", defaultConfigPath, "configuration file")
	return cmd
}

// up runs the proxy until ctx is done.
func up(ctx context.Context, path string) error {
	store, err := config.NewStore(path)
	if err != nil {
		return err
	}
	cfg := store.Current()

	var tlsConfig *tls.Config
	if cfg.TLS != nil {
		issuer, err := tlsutil.LoadIssuer(cfg.TLS.CACert, cfg.TLS.CAKey)
		if err != nil {
			return err
		}
		tlsConfig = &tls.Config{GetCertificate: issuer.GetCertificate}
	}
	for _, r := range cfg.Routes {
		if r.Shadow != nil {
			slog.Warn("shadowing is not implemented yet, so this route only reaches its primary upstream",
				"host", r.Host, "path_prefix", r.PathPrefix)
		}
	}

	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return err
	}
	slog.Info("listening", "address", ln.Addr().String(), "tls", tlsConfig != nil)

	background, stopBackground := context.WithCancel(ctx)
	var wg sync.WaitGroup
	defer wg.Wait()
	defer stopBackground()
	wg.Go(func() {
		if err := store.Watch(background); err != nil {
			slog.Error("hot reload is off", "error", err)
		}
	})
	return proxy.Serve(ctx, ln, proxy.New(background, store.Current), tlsConfig, cfg.Timeouts)
}
