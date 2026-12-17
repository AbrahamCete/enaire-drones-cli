package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime/debug"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata"

	"github.com/AbrahamCete/enaire-drones-cli/internal/cli"
	"github.com/AbrahamCete/enaire-drones-cli/internal/enaire"
	"github.com/AbrahamCete/enaire-drones-cli/internal/mcp"
)

var version = ""

func resolveVersion() string {
	if v := strings.TrimSpace(version); v != "" {
		return v
	}
	if bi, ok := debug.ReadBuildInfo(); ok {
		if v := strings.TrimSpace(bi.Main.Version); v != "" && v != "(devel)" {
			return v
		}
		var rev, ts string
		for _, s := range bi.Settings {
			switch s.Key {
			case "vcs.revision":
				rev = s.Value
			case "vcs.time":
				ts = s.Value
			}
		}
		if len(rev) >= 12 {
			if parsed, err := time.Parse(time.RFC3339, ts); err == nil {
				return fmt.Sprintf("v0.0.0-%s-%s", parsed.UTC().Format("20060102150405"), rev[:12])
			}
			return rev[:12]
		}
	}
	return "dev"
}

func runMain(ctx context.Context, args []string, lookupEnv func(string) (string, bool), stdin io.Reader, stdout, stderr io.Writer) int {
	var opts []enaire.ClientOption
	// L01: Fail closed when ENAIRE_DRONES_BASE_URL is explicitly set to blank/whitespace.
	if envURL, ok := lookupEnv("ENAIRE_DRONES_BASE_URL"); ok {
		validated, err := enaire.ValidateLoopbackBaseURL(envURL)
		if err != nil {
			return cli.WriteError(stderr, cli.EffectiveHumanFlag(args), err)
		}
		opts = append(opts, enaire.WithBaseURL(validated))
	}

	ver := resolveVersion()
	app := &cli.App{
		Version: ver,
		Client:  enaire.NewClient(opts...),
		Stdin:   stdin,
		Stdout:  stdout,
		Stderr:  stderr,
		RunMCP: func(ctx context.Context, c *enaire.Client, in io.Reader, out io.Writer) error {
			return mcp.ServeStdio(ctx, c, ver, in, out)
		},
	}
	return app.Run(ctx, args)
}

func main() {
	ignoreSIGPIPE()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(runMain(ctx, os.Args[1:], os.LookupEnv, os.Stdin, os.Stdout, os.Stderr))
}
