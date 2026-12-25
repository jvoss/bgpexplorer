package server

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"golang.org/x/term"

	"github.com/jvoss/bgpexplorer/internal/api"
	"github.com/jvoss/bgpexplorer/internal/auth"
	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/pki"
	"github.com/jvoss/bgpexplorer/internal/version"
)

const usage = `Usage: bgpx-server [command]

Commands:
  serve                        run the server (default)
  migrate                      update the database schemas and exit
  user create NAME ROLE        add a user or reset their password and role;
                               reads the password from standard input
  pki init DIR                 create a certificate authority for collectors
  pki issue DIR NAME [HOST...] issue a certificate; NAME is the collector ID
  health                       ask the running server whether it is ready
  openapi                      print the API description
  version                      print the version

The server reads its settings from BGPX_* environment variables. See README.md.
`

// Main runs one command.
func Main(ctx context.Context, args []string, in io.Reader, stdout io.Writer, log *slog.Logger) error {
	if len(args) == 0 {
		args = []string{"serve"}
	}
	switch strings.Join(args[:min(2, len(args))], " ") {
	case "pki init":
		if len(args) == 3 {
			return pki.InitCA(args[2])
		}
	case "pki issue":
		if len(args) >= 4 {
			return pki.Issue(args[2], args[3], args[4:])
		}
	case "user create":
		if len(args) == 4 {
			return withConfig(func(c *Config) error { return createUser(ctx, c, args[2], args[3], in) })
		}
	case "serve":
		return withConfig(func(c *Config) error { return Run(ctx, c, log) })
	case "migrate":
		return withConfig(func(c *Config) error { return Migrate(ctx, c) })
	case "health":
		return health(ctx, os.Getenv("BGPX_METRICS_LISTEN"))
	case "openapi":
		b, err := api.Spec()
		if err != nil {
			return err
		}
		return say(stdout, string(b))
	case "version":
		return say(stdout, version.Version+"\n")
	case "help", "-h", "--help":
		return say(stdout, usage)
	}
	_ = say(stdout, usage)
	return errors.New("unknown command or wrong arguments")
}

// health lets a container check itself without a shell or curl.
func health(ctx context.Context, listen string) error {
	_, port, err := net.SplitHostPort(cmp.Or(listen, defaultMetrics))
	if err != nil {
		return fmt.Errorf("read BGPX_METRICS_LISTEN: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+net.JoinHostPort("127.0.0.1", port)+"/readyz", http.NoBody) //nolint:gosec // this host, on the operator's port
	if err != nil {
		return fmt.Errorf("create request: %w", err)
	}
	resp, err := http.DefaultClient.Do(req) //nolint:gosec // as above
	if err != nil {
		return fmt.Errorf("the server does not answer: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("the server is not ready: status %d", resp.StatusCode)
	}
	return nil
}

func say(w io.Writer, s string) error {
	if _, err := io.WriteString(w, s); err != nil {
		return fmt.Errorf("write output: %w", err)
	}
	return nil
}

func withConfig(f func(*Config) error) error {
	c, err := LoadConfig(os.Getenv)
	if err != nil {
		return err
	}
	return f(c)
}

// readPassword reads a line. Somebody who types it gets a prompt, and nobody
// sees what they type.
func readPassword(in io.Reader) (string, error) {
	if f, ok := in.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
		fmt.Fprint(os.Stderr, "Password: ")
		b, err := term.ReadPassword(int(f.Fd()))
		fmt.Fprintln(os.Stderr)
		if err != nil {
			return "", fmt.Errorf("read password: %w", err)
		}
		return string(b), nil
	}
	password, err := bufio.NewReader(in).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", fmt.Errorf("read password: %w", err)
	}
	return strings.TrimRight(password, "\r\n"), nil
}

func createUser(ctx context.Context, c *Config, name, role string, in io.Reader) error {
	if !auth.Role(role).Allows(auth.Viewer) {
		return errors.New("the role must be viewer, operator or admin")
	}
	password, err := readPassword(in)
	if err != nil {
		return err
	}
	meta, err := metastore.Open(ctx, c.Postgres)
	if err != nil {
		return err
	}
	defer meta.Close()
	if err := meta.Migrate(ctx); err != nil {
		return err
	}
	hash, err := auth.New(meta).HashPassword(ctx, name, password)
	if err != nil {
		return err
	}
	_, err = meta.CreateUser(ctx, name, hash, role)
	if errors.Is(err, metastore.ErrConflict) {
		u, err := meta.UserByName(ctx, name)
		if err != nil {
			return err
		}
		if err := meta.SetPassword(ctx, u.ID, hash, false); err != nil {
			return err
		}
		if err := meta.UpdateUser(ctx, u.ID, role, false); err != nil {
			return err
		}
		return meta.Audit(ctx, "command line", "user.reset", name, "", map[string]any{"role": role})
	}
	if err != nil {
		return err
	}
	return meta.Audit(ctx, "command line", "user.create", name, "", map[string]any{"role": role})
}
