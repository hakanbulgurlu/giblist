// giblist-go: GİB e-Fatura / e-İrsaliye mükellef listesi servisi.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

type App struct {
	cfg     Config
	db      *pgxpool.Pool
	ctx     context.Context
	syncMu  sync.Mutex
	syncing atomic.Bool
	jobs    sync.WaitGroup
	cache   sync.Map
	metrics metrics
}

func (a *App) startSync() {
	a.jobs.Add(1)
	go func() {
		defer a.jobs.Done()
		if err := a.Sync(a.ctx); err != nil {
			slog.Error("senkronizasyon başarısız", "err", err)
		}
	}()
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cfg := loadConfig()
	db, err := openDB(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer db.Close()
	app := &App{cfg: cfg, db: db, ctx: ctx}

	// "giblist-go sync": tek sefer çalışıp çıkar (orijinaldeki Worker).
	if len(os.Args) > 1 && os.Args[1] == "sync" {
		return app.Sync(ctx)
	}

	go func() {
		var due bool
		err := db.QueryRow(ctx, "SELECT coalesce("+nowTR+" - last_sync_at > make_interval(secs => $1), true) FROM sync_meta",
			cfg.SyncInterval.Seconds()).Scan(&due)
		if err != nil || due {
			app.startSync()
		}
		ticker := time.NewTicker(cfg.SyncInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				app.startSync()
			}
		}
	}()

	srv := &http.Server{Addr: cfg.Addr, Handler: app.routes(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdown); err != nil {
			slog.Warn("kapatma", "err", err)
		}
	}()
	slog.Info("hazır", "adres", "http://"+cfg.Addr)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	app.jobs.Wait()
	return nil
}

func main() {
	if err := run(); err != nil {
		slog.Error("çıkılıyor", "err", err)
		os.Exit(1)
	}
}
