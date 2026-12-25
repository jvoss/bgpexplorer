// Command bgpx-server stores what collectors report and serves the API and web
// interface.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/jvoss/bgpexplorer/internal/obs"
	"github.com/jvoss/bgpexplorer/internal/server"
)

func main() {
	os.Exit(run())
}

func run() int {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	log := obs.Logger()
	if err := server.Main(ctx, os.Args[1:], os.Stdin, os.Stdout, log); err != nil {
		log.Error("stopped", "error", err)
		return 1
	}
	return 0
}
