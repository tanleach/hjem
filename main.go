package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"
	_ "time/tzdata"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		slog.Error("hjem", "error", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) > 0 {
		if args[0] == "mcp" {
			return runMCP(args[1:])
		}
		if len(args) != 2 || args[0] != "backup" {
			return errors.New("usage: hjem [backup NEW_FILE | mcp [--allow-writes]]")
		}
		return backup(env("HJEM_DB", "hjem.db"), args[1])
	}

	location, err := time.LoadLocation(env("HJEM_TZ", "UTC"))
	if err != nil {
		return fmt.Errorf("HJEM_TZ: %w", err)
	}
	childrenTab, err := strconv.ParseBool(env("HJEM_CHILDREN_TAB", "true"))
	if err != nil {
		return fmt.Errorf("HJEM_CHILDREN_TAB: use true or false: %w", err)
	}
	db, err := openStore(env("HJEM_DB", "hjem.db"))
	if err != nil {
		return err
	}
	defer db.Close()

	app := newApp(db, location)
	app.hideChildren = !childrenTab
	server := &http.Server{
		Addr:              env("HJEM_ADDR", "127.0.0.1:8080"),
		Handler:           app.routes(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	done := make(chan error, 1)
	go func() {
		slog.Info("listening", "address", server.Addr, "timezone", location)
		done <- server.ListenAndServe()
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return server.Shutdown(shutdown)
	}
}

func env(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}
