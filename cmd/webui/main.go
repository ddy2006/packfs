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
	"github.com/ddy2006/packfs/cmd/webui/pipeline"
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
	jobDir := flag.String("job-dir", "", "workflow job directory (default: $PACKFS_WEBUI_JOB_DIR, $PACKFS_STORE_ROOT/jobs, or <db-dir>/../jobs)")
	packfsBin := flag.String("packfs-bin", "", "packfs CLI binary for data-plane job steps (default: $PACKFS_BIN or packfs)")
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

	jobRoot := *jobDir
	if jobRoot == "" {
		jobRoot = pipeline.DefaultJobDir(*dbDir)
	}
	runner := pipeline.New(pipeline.Options{
		DBDir:     *dbDir,
		JobDir:    jobRoot,
		PackfsBin: *packfsBin,
		Pool:      pool,
	})
	api := handler.New(pool, *dbDir)
	api.JobRun = runner.Run

	srv := &http.Server{
		Addr:              *addr,
		Handler:           router.New(api, assets),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	fmt.Fprintf(os.Stderr, "packfs WebUI starting on %s\n", *addr)
	fmt.Fprintf(os.Stderr, "  → WebUI:   http://%s\n", *addr)
	fmt.Fprintf(os.Stderr, "  → API:     http://%s/api/health\n", *addr)
	fmt.Fprintf(os.Stderr, "  → dataset: %s\n", *dbDir)
	fmt.Fprintf(os.Stderr, "  → jobs:    %s\n", jobRoot)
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
