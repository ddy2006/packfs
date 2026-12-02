// Command webui runs the packfs metadata WebUI and REST API server.
package main

import (
	"context"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/ddy2006/packfs/cmd/webui/handler"
	"github.com/ddy2006/packfs/cmd/webui/router"
	"github.com/ddy2006/packfs/internal/dataset"
	"github.com/ddy2006/packfs/internal/db"
	"github.com/sirupsen/logrus"
)

func main() {
	defaultAddr := os.Getenv("PACKFS_WEBUI_ADDR")
	if defaultAddr == "" {
		defaultAddr = "127.0.0.1:8080"
	}
	addr := flag.String("addr", defaultAddr, "listen address")
	dbDir := flag.String("db-dir", dataset.DefaultDBDir(), "directory containing dataset SQLite files")
	flag.Parse()

	pgCtx, cancelPG := context.WithTimeout(context.Background(), 5*time.Second)
	pool, pgErr := db.OpenPostgres(pgCtx)
	cancelPG()
	if pgErr != nil {
		logrus.Warnf("PostgreSQL unavailable, arcset API disabled: %v", pgErr)
	} else {
		defer pool.Close()
	}

	assets := staticFS()
	if assets == nil {
		logrus.Fatal("failed to load embedded WebUI assets")
	}

	srv := &http.Server{
		Addr:              *addr,
		Handler:           router.New(handler.New(pool, *dbDir), assets),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	fmt.Fprintf(os.Stderr, "packfs WebUI starting on %s\n", *addr)
	fmt.Fprintf(os.Stderr, "  → WebUI:   http://%s\n", *addr)
	fmt.Fprintf(os.Stderr, "  → API:     http://%s/api/health\n", *addr)
	fmt.Fprintf(os.Stderr, "  → dataset: %s\n", *dbDir)
	if pool != nil {
		fmt.Fprintln(os.Stderr, "  → postgres: connected")
	} else {
		fmt.Fprintln(os.Stderr, "  → postgres: unavailable")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 1)
	go func() {
		logrus.Infof("packfs-webui listening on %s", *addr)
		errCh <- srv.ListenAndServe()
	}()

	select {
	case err := <-errCh:
		if err != nil && err != http.ErrServerClosed {
			logrus.Fatalf("listen and serve: %v", err)
		}
	case <-ctx.Done():
		logrus.Info("shutting down packfs-webui")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			logrus.WithError(err).Warn("webui shutdown incomplete")
		}
	}
}
