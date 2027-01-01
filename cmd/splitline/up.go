package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"sync"
	"syscall"

	"github.com/RudraBhungaliya/SplitLine/internal/config"
	"github.com/RudraBhungaliya/SplitLine/internal/metrics"
	"github.com/RudraBhungaliya/SplitLine/internal/proxy"
	"github.com/RudraBhungaliya/SplitLine/internal/shadow"
	"github.com/RudraBhungaliya/SplitLine/internal/tlsutil"
	"github.com/RudraBhungaliya/SplitLine/internal/tui"
	"github.com/spf13/cobra"
)

func newUpCmd() *cobra.Command {
	var path string
	var dashboard bool
	cmd := &cobra.Command{
		Use:   "up",
		Short: "Start the proxy",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			// After the first signal starts the shutdown, a second one kills.
			context.AfterFunc(ctx, stop)
			if dashboard && !isTerminal(os.Stdout) {
				return errors.New("--tui needs a terminal")
			}
			return up(ctx, path, dashboard)
		},
	}
	cmd.Flags().StringVarP(&path, "config", "c", defaultConfigPath, "configuration file")
	cmd.Flags().BoolVar(&dashboard, "tui", false, "show a live dashboard; redirect standard error to keep the log")
	return cmd
}

func isTerminal(f *os.File) bool {
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

// up runs the proxy until ctx is done, or the user closes the dashboard.
func up(ctx context.Context, path string, dashboard bool) error {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	store, err := config.NewStore(path)
	if err != nil {
		return err
	}
	cfg := store.Current()
	log := tui.NewLog(os.Stderr)
	if dashboard && isTerminal(os.Stderr) {
		log.Forward(nil) // it would garble the screen
	}
	if cfg.Logging.Format == "json" {
		slog.SetDefault(slog.New(slog.NewJSONHandler(log, nil)))
	} else {
		slog.SetDefault(slog.New(slog.NewTextHandler(log, nil)))
	}

	var tlsConfig *tls.Config
	if cfg.TLS != nil {
		issuer, err := tlsutil.LoadIssuer(cfg.TLS.CACert, cfg.TLS.CAKey)
		if err != nil {
			return err
		}
		tlsConfig = &tls.Config{GetCertificate: issuer.GetCertificate}
	}
	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return err
	}
	var admin net.Listener
	if cfg.Admin != "" {
		if admin, err = net.Listen("tcp", cfg.Admin); err != nil {
			ln.Close()
			return fmt.Errorf("admin: %w", err)
		}
	}
	slog.Info("listening", "address", ln.Addr().String(), "tls", tlsConfig != nil)

	// Shadowing and health checks continue while the last requests drain.
	background, stopBackground := context.WithCancel(context.WithoutCancel(ctx))
	var wg sync.WaitGroup
	defer wg.Wait()
	defer stopBackground()
	wg.Go(func() {
		if err := store.Watch(background); err != nil {
			slog.Error("hot reload is off", "error", err)
		}
	})
	handler := proxy.New(background, store.Current)
	if admin != nil {
		slog.Info("serving metrics", "address", admin.Addr().String())
		endpoints := metrics.NewHandler(handler, func() bool { return ctx.Err() == nil })
		wg.Go(func() {
			if err := proxy.Serve(background, admin, endpoints, nil, cfg.Timeouts); err != nil {
				slog.Error("metrics are off", "error", err)
			}
		})
	}
	if dashboard {
		wg.Go(func() {
			err := tui.Run(ctx, handler, ln.Addr().String(), cfg.Shadowing.Queue, log)
			log.Forward(os.Stderr)
			if err != nil {
				slog.Error("the dashboard failed, the proxy keeps running", "error", err)
				return
			}
			stop()
		})
	}
	err = proxy.Serve(ctx, ln, handler, tlsConfig, cfg.Timeouts)
	stopBackground()
	handler.Close()
	if s := handler.ShadowStats(); s != (shadow.Stats{}) {
		slog.Info("shadow traffic totals", "sent", s.Sent, "failed", s.Failed, "dropped_queue_full", s.QueueFull,
			"dropped_memory_full", s.MemoryFull, "skipped_too_large", s.TooLarge, "skipped_incomplete", s.Incomplete,
			"matched", s.Matched, "drifted", s.Drifted)
	}
	if r := handler.Recorded(); r.Frames.Load()+r.Dropped.Load()+r.Skipped.Load() > 0 {
		slog.Info("recording totals", "requests", r.Frames.Load(), "bytes", r.Bytes.Load(),
			"dropped", r.Dropped.Load(), "skipped", r.Skipped.Load())
	}
	return err
}
