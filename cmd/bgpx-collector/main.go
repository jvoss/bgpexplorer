// Command bgpx-collector peers with routers over BGP and BMP and ships what
// they announce to a bgpexplorer server.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/jvoss/bgpexplorer/internal/collector"
	"github.com/jvoss/bgpexplorer/internal/obs"
	"github.com/jvoss/bgpexplorer/internal/version"
)

func main() {
	path := flag.String("config", "/etc/bgpx/collector.yaml", "configuration `file`")
	check := flag.Bool("check", false, "validate the configuration and exit")
	flag.Parse()
	log := obs.Logger()
	if err := run(*path, *check, log); err != nil {
		log.Error("collector stopped", "error", err)
		os.Exit(1)
	}
}

func run(path string, check bool, log *slog.Logger) error {
	cfg, err := collector.LoadConfig(path)
	if err != nil {
		return fmt.Errorf("load configuration: %w", err)
	}
	if check {
		log.Info("configuration is valid")
		return nil
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	log.Info("starting collector", "id", cfg.ID, "version", version.Version)
	c, err := collector.New(ctx, cfg, log)
	if err != nil {
		return fmt.Errorf("start: %w", err)
	}
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	go func() {
		for range hup {
			next, err := collector.LoadConfig(path)
			if err == nil {
				err = c.Reload(ctx, next)
			}
			if err != nil {
				log.Error("reload failed, keeping the running configuration", "error", err)
				continue
			}
			log.Info("configuration reloaded")
		}
	}()
	if err := c.Run(ctx); err != nil {
		return fmt.Errorf("run: %w", err)
	}
	return nil
}
