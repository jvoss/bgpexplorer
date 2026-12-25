// Command bgpx-sim plays a small provider network against a collector, for
// demonstrations and load tests.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/jvoss/bgpexplorer/internal/obs"
	"github.com/jvoss/bgpexplorer/internal/sim"
)

func main() {
	log := obs.Logger()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, log); err != nil {
		log.Error("simulator stopped", "error", err)
		os.Exit(1) //nolint:gocritic // nothing left to clean up
	}
}

func run(ctx context.Context, log *slog.Logger) error {
	cfg := sim.Config{Log: log}
	flag.StringVar(&cfg.BGP, "bgp", "127.0.0.1:179", "collector BGP `address`")
	flag.StringVar(&cfg.BMP, "bmp", "127.0.0.1:11019", "collector BMP `address`, or empty")
	flag.IntVar(&cfg.Prefixes, "prefixes", 20000, "size of the simulated global table")
	flag.Float64Var(&cfg.Churn, "churn", 5, "destinations that change per second")
	flag.DurationVar(&cfg.Settle, "settle", 12*time.Minute, "quiet time before the first incident")
	flag.DurationVar(&cfg.Incidents, "incidents", time.Minute, "time between staged incidents, 0 for none")
	flag.StringVar(&cfg.Second, "bgp2", "", "second collector `address` for redundant sessions")
	flag.IntVar(&cfg.Fleet, "fleet", 0, "extra routers, from 127.0.16.0 upward")
	flag.IntVar(&cfg.VPNs, "vpns", 0, "extra customer VPNs on those routers")
	roas := flag.String("roas", "", "write matching RPKI data to this `file`")
	api := flag.String("api", "", "server `URL` to load the VRF catalog into; reads SIM_USER and SIM_PASSWORD")
	load := flag.Int("load", 0, "instead, send this many routes from each router")
	routers := flag.Int("routers", 4, "routers in a load test")
	lab := flag.String("lab", "", "instead, write certificates and collector configurations for a lab to this `directory`")
	server := flag.String("server", "server:7443", "server `address` for those collectors")
	flag.Parse()
	if *lab != "" {
		return sim.Lab{Dir: *lab, Server: *server}.Write()
	}
	if *load > 0 {
		sim.Load(ctx, cfg.BGP, *routers, *load, log)
		return nil
	}
	n := sim.NewNetwork(cfg)
	if *roas != "" {
		if err := writeROAs(n, *roas); err != nil {
			return err
		}
	}
	if *api != "" {
		go func() {
			for ctx.Err() == nil {
				err := seed(ctx, strings.TrimRight(*api, "/"), cfg.VPNs)
				if err == nil {
					log.Info("loaded the VRF catalog, the routers and their locations")
					return
				}
				log.Info("waiting for the server", "error", err)
				time.Sleep(3 * time.Second)
			}
		}()
	}
	n.Run(ctx)
	return nil
}

func writeROAs(n *sim.Network, path string) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".roas")
	if err != nil {
		return fmt.Errorf("create ROA file: %w", err)
	}
	if err := n.Internet.WriteROAs(f); err != nil {
		return err
	}
	if err := f.Chmod(0o644); err != nil {
		return fmt.Errorf("share ROA file: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("write ROA file: %w", err)
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return fmt.Errorf("replace ROA file: %w", err)
	}
	return nil
}

func seed(ctx context.Context, api string, vpns int) error {
	jar, err := cookiejar.New(nil)
	if err != nil {
		return fmt.Errorf("create cookie jar: %w", err)
	}
	c := &http.Client{Jar: jar, Timeout: 20 * time.Second}
	send := func(method, path string, body any) error {
		b, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("encode request: %w", err)
		}
		req, err := http.NewRequestWithContext(ctx, method, api+path, bytes.NewReader(b))
		if err != nil {
			return fmt.Errorf("create request: %w", err)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := c.Do(req)
		if err != nil {
			return fmt.Errorf("call the server: %w", err)
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode >= http.StatusMultipleChoices {
			return fmt.Errorf("%s: status %d", path, resp.StatusCode)
		}
		return nil
	}
	post := func(path string, body any) error { return send(http.MethodPost, path, body) }
	if err := post("/api/v1/auth/login", map[string]string{"username": os.Getenv("SIM_USER"), "password": os.Getenv("SIM_PASSWORD")}); err != nil {
		return err
	}
	type vrf struct {
		Name        string   `json:"name"`
		Description string   `json:"description"`
		Customer    string   `json:"customer"`
		Import      []string `json:"import_targets"`
		Export      []string `json:"export_targets"`
	}
	var vrfs []vrf
	for _, v := range append(sim.Catalog(), sim.Customers(vpns)...) {
		vrfs = append(vrfs, vrf{v.Name, v.Description, v.Customer, v.Import, v.Export})
	}
	if err := post("/api/v1/vrfs/import", map[string]any{"vrfs": vrfs}); err != nil {
		return err
	}
	if err := send(http.MethodPut, "/api/v1/as-names/public", map[string]any{"list": sim.PublicASNames}); err != nil {
		return err
	}
	if err := post("/api/v1/as-names/own/import", sim.ASNames()); err != nil {
		return err
	}
	own, public := sim.Communities()
	if err := post("/api/v1/communities/own/import", own); err != nil {
		return err
	}
	if err := send(http.MethodPut, "/api/v1/communities/public", map[string]any{"list": public}); err != nil {
		return err
	}
	neighbors, locations := sim.Neighbors()
	if err := post("/api/v1/locations/import", locations); err != nil {
		return err
	}
	return post("/api/v1/neighbors/import", neighbors)
}
