package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	"whereis.gall.family/internal/common"
	"whereis.gall.family/internal/config"
	"whereis.gall.family/internal/server"
	"whereis.gall.family/internal/store"
	"whereis.gall.family/internal/update"
)

var (
	version = "dev"
	commit  = "unknown"
	date    = "unknown"
)

func init() {
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, s := range info.Settings {
			switch s.Key {
			case "vcs.revision":
				if commit == "unknown" {
					commit = s.Value
				}
			case "vcs.time":
				if date == "unknown" {
					date = s.Value
				}
			}
		}
	}
}

func main() {
	configPath := flag.String("config", common.EnvOrDefault("WHEREIS_CONFIG", ""), "Path to YAML config file")
	addr := flag.String("addr", "", "HTTP listen address (overrides config/env)")
	dbPath := flag.String("db", "", "SQLite database path (overrides config/env)")
	secret := flag.String("session-secret", "", "Session cookie secret (overrides config/env)")
	secureCookies := flag.Bool("secure-cookies", false, "Set Secure flag on session cookies (overrides config)")
	trustedProxy := flag.String("trusted-proxy", "", "Comma-separated trusted proxy CIDRs (overrides config/env)")
	requestBin := flag.Bool("request-bin", false, "Enable the unauthenticated request bin endpoint")
	resetAdmin := flag.Bool("reset-admin-password", false, "Reset the admin password and exit")
	adminUser := flag.String("admin-username", "admin", "Admin username for reset")
	adminPass := flag.String("admin-password", "", "New admin password (leave empty to generate one)")
	showVersion := flag.Bool("version", false, "Print version and exit")
	checkUpdate := flag.Bool("check-update", false, "Check GitHub for a newer release and exit")
	doUpdate := flag.Bool("update", false, "Download and install the latest release, then exit (restart the service afterwards)")
	flag.Parse()

	update.Version = version
	update.Commit = commit

	if *showVersion {
		fmt.Printf("whereis %s (commit %s, built %s)\n", version, commit, date)
		os.Exit(0)
	}

	if *checkUpdate || *doUpdate {
		runcCtx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		if err := runUpdateCLI(runcCtx, *checkUpdate, *doUpdate); err != nil {
			slog.Error("update failed", "error", err)
			os.Exit(1)
		}
		os.Exit(0)
	}

	cfg, err := config.Load(resolveConfigPath(*configPath))
	if err != nil {
		slog.Error("failed to load config", "error", err)
		os.Exit(1)
	}
	config.ApplyEnv(&cfg)

	// Flags have highest precedence.
	if *addr != "" {
		cfg.Addr = *addr
	}
	if *dbPath != "" {
		cfg.DBPath = *dbPath
	}
	if *secret != "" {
		cfg.SessionSecret = *secret
	}
	if *trustedProxy != "" {
		cfg.TrustedProxies = nil
		for _, p := range strings.Split(*trustedProxy, ",") {
			p = strings.TrimSpace(p)
			if p != "" {
				cfg.TrustedProxies = append(cfg.TrustedProxies, p)
			}
		}
	}
	flag.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "secure-cookies":
			cfg.SecureCookies = *secureCookies
		case "request-bin":
			cfg.RequestBinEnabled = *requestBin
		}
	})

	if cfg.SessionSecret == "" {
		generated, err := common.GenerateSecret()
		if err != nil {
			slog.Error("failed to generate session secret", "error", err)
			os.Exit(1)
		}
		cfg.SessionSecret = generated
		slog.Warn("using generated session secret; set WHEREIS_SESSION_SECRET for persistence across restarts")
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	db, err := store.New(ctx, cfg.DBPath)
	if err != nil {
		slog.Error("failed to open database", "error", err)
		os.Exit(1)
	}
	defer db.Close()

	if *resetAdmin {
		password := *adminPass
		generated := false
		if password == "" {
			password, err = common.GeneratePassword(24)
			if err != nil {
				slog.Error("failed to generate password", "error", err)
				os.Exit(1)
			}
			generated = true
		}
		if err := db.SetAdminPassword(ctx, *adminUser, password); err != nil {
			slog.Error("failed to reset admin password", "error", err)
			os.Exit(1)
		}
		fmt.Fprintf(os.Stdout, "\n=== Admin password reset ===\n")
		fmt.Fprintf(os.Stdout, "Username: %s\n", *adminUser)
		if generated {
			fmt.Fprintf(os.Stdout, "Password: %s\n", password)
		} else {
			fmt.Fprintf(os.Stdout, "Password: (set from command line)\n")
		}
		fmt.Fprintf(os.Stdout, "============================\n\n")
		os.Exit(0)
	}

	if created, username, password, err := ensureAdmin(ctx, db); err != nil {
		slog.Error("failed to ensure admin user", "error", err)
		os.Exit(1)
	} else if created {
		fmt.Fprintf(os.Stdout, "\n=== Initial admin credentials ===\n")
		fmt.Fprintf(os.Stdout, "Username: %s\nPassword: %s\n", username, password)
		fmt.Fprintf(os.Stdout, "=================================\n\n")
	}

	handler, err := server.NewServer(db, cfg)
	if err != nil {
		slog.Error("failed to create server", "error", err)
		os.Exit(1)
	}

	srv := &http.Server{
		Addr:         cfg.Addr,
		Handler:      handler,
		ReadTimeout:  10 * time.Second,
		WriteTimeout: 30 * time.Second,
		IdleTimeout:  120 * time.Second,
	}

	go func() {
		slog.Info("starting server", "addr", cfg.Addr)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			slog.Error("server error", "error", err)
			os.Exit(1)
		}
	}()

	go pruneLocations(ctx, db, cfg.LocationHistoryRetention)

	<-ctx.Done()

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		slog.Error("shutdown error", "error", err)
	}
}

// runUpdateCLI implements -check-update and -update outside the server, so it
// can run with elevated privileges (e.g. sudo) when the service user cannot
// write to the binary directory.
func runUpdateCLI(ctx context.Context, check, apply bool) error {
	client := update.NewClient()
	if apply {
		res, err := client.Apply(ctx)
		if err != nil {
			return err
		}
		fmt.Printf("Updated whereis %s -> %s\n", res.From, res.To)
		if res.BackupPath != "" {
			fmt.Printf("Previous binary kept at %s for rollback\n", res.BackupPath)
		}
		fmt.Println("Restart the service to run the new version (e.g. systemctl restart whereis).")
		return nil
	}
	st, err := client.Status(ctx)
	if err != nil {
		return err
	}
	fmt.Printf("Current: %s\nLatest:  %s\n", st.Current, st.Latest)
	switch {
	case !st.PlatformSupported:
		fmt.Println("Self-update is not supported on this platform.")
	case st.UpdateAvailable:
		fmt.Printf("Update available! Run: %s -update\n", os.Args[0])
	default:
		fmt.Println("Up to date.")
	}
	return nil
}

// resolveConfigPath returns an explicit config path, or auto-detects config.yaml/config.yml.
func resolveConfigPath(flagValue string) string {
	if flagValue != "" {
		return flagValue
	}
	for _, name := range []string{"config.yaml", "config.yml"} {
		if _, err := os.Stat(name); err == nil {
			return name
		}
	}
	return ""
}

// pruneLocations periodically deletes location reports older than the retention
// window. It runs once immediately on startup and then hourly.
func pruneLocations(ctx context.Context, st *store.Store, retention time.Duration) {
	if retention <= 0 {
		return
	}
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}
		cutoff := time.Now().UTC().Add(-retention)
		n, err := st.DeleteLocationsBefore(ctx, cutoff)
		if err != nil {
			slog.Error("failed to prune location history", "error", err)
		} else if n > 0 {
			slog.Info("pruned location history", "rows", n, "cutoff", cutoff)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// ensureAdmin creates a random admin user if none exists.
func ensureAdmin(ctx context.Context, st *store.Store) (bool, string, string, error) {
	admins, err := st.ListAdmins(ctx)
	if err != nil {
		return false, "", "", err
	}
	if len(admins) > 0 {
		return false, "", "", nil
	}
	username := "admin"
	password, err := common.GeneratePassword(24)
	if err != nil {
		return false, "", "", err
	}
	if err := st.CreateAdmin(ctx, username, password); err != nil {
		return false, "", "", err
	}
	return true, username, password, nil
}
