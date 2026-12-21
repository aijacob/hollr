// Command hollr runs the Hollr support desk: one binary, one data folder.
//
//	hollr                         start the server (default :9000, ./data)
//	hollr reset-password EMAIL    set a new password for an agent
//	hollr version                 print the version
//
// Configuration comes from flags or HOLLR_* environment variables.
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/aijacob/hollr/internal/core"
	"github.com/aijacob/hollr/internal/server"
)

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func main() {
	cfg := core.Config{}
	fs := flag.NewFlagSet("hollr", flag.ExitOnError)
	fs.StringVar(&cfg.Addr, "addr", env("HOLLR_ADDR", ":9000"), "listen address")
	fs.StringVar(&cfg.DataDir, "data", env("HOLLR_DATA", "data"), "data directory (database, uploads, secret key)")
	fs.StringVar(&cfg.DatabaseURL, "db", env("HOLLR_DATABASE_URL", ""), "database: a SQLite file path (default <data>/hollr.db) or a postgres:// URL")
	fs.StringVar(&cfg.BaseURL, "url", env("HOLLR_URL", ""), "public URL, e.g. https://support.example.com")
	fs.StringVar(&cfg.Secret, "secret", env("HOLLR_SECRET", ""), "encryption secret (default: generated into <data>/secret.key)")
	debug := fs.Bool("debug", env("HOLLR_DEBUG", "") != "", "verbose logs")
	fs.BoolVar(&cfg.AllowPrivateURLs, "allow-private-urls", env("HOLLR_ALLOW_PRIVATE_URLS", "") != "",
		"let callbacks, webhooks and AI actions reach loopback/LAN addresses and plain http (metadata stays blocked)")

	args := os.Args[1:]
	cmd := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd, args = args[0], args[1:]
	}
	_ = fs.Parse(args)

	level := slog.LevelInfo
	if *debug {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))

	switch cmd {
	case "version":
		fmt.Println("hollr", core.Version)
		return
	case "reset-password":
		if err := resetPassword(cfg, log, fs.Args()); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
		return
	case "", "serve":
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q (try: serve, reset-password, version)\n", cmd)
		os.Exit(2)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	app, err := core.New(ctx, cfg, log)
	if err != nil {
		log.Error("startup failed", "err", err)
		os.Exit(1)
	}
	defer app.Close()
	app.Start(ctx)

	srv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           server.New(app).Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}
	go func() {
		log.Info("hollr is running", "version", core.Version, "addr", cfg.Addr, "url", app.PublicURL(), "db", app.DB.Driver)
		if app.NeedsSetup(ctx) {
			log.Info("open the URL above to create the first admin account")
		}
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("server stopped", "err", err)
			stop()
		}
	}()
	<-ctx.Done()
	log.Info("shutting down")
	shutdown, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdown)
}

func resetPassword(cfg core.Config, log *slog.Logger, args []string) error {
	if len(args) != 1 {
		return errors.New("usage: hollr reset-password EMAIL (reads the new password from HOLLR_NEW_PASSWORD or stdin)")
	}
	pw := os.Getenv("HOLLR_NEW_PASSWORD")
	if pw == "" {
		fmt.Fprint(os.Stderr, "New password: ")
		line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		pw = strings.TrimSpace(line)
	}
	ctx := context.Background()
	app, err := core.New(ctx, cfg, log)
	if err != nil {
		return err
	}
	defer app.Close()
	u, err := app.GetUserByEmail(ctx, args[0])
	if err != nil {
		return fmt.Errorf("no agent with email %s", args[0])
	}
	if _, err := app.UpdateUser(ctx, core.Actor{Type: "system", Name: "CLI"}, u.ID, core.UserInput{Password: pw, Status: "active", MaxOpen: -1}); err != nil {
		return err
	}
	fmt.Println("Password updated for", u.Email)
	return nil
}
