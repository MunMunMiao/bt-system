package cli

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/spf13/cobra"
	"github.com/uptrace/bun"

	"bt-system/internal/config"
	"bt-system/internal/db"
	"bt-system/internal/handler"
	"bt-system/internal/queue"
	"bt-system/internal/repository"
	"bt-system/internal/usecase"
)

var serverCmd = &cobra.Command{
	Use:   "server",
	Short: "Start the HTTP API server",
	RunE: func(cmd *cobra.Command, args []string) error {
		cfg := config.Load("server", cmd.Flags())
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		handleSignals(cancel)
		if !cfg.DatabaseConfigured {
			return errors.New("database configuration missing: set DATABASE_URL or config.common.database_url/server.database_url")
		}
		database, err := connectDatabaseWithRetry(ctx, cfg)
		if err != nil {
			return err
		}
		repo := repository.New(database)

		if !cfg.NatsConfigured {
			return errors.New("nats configuration missing: set NATS_URL or config.common.nats_url/server.nats_url")
		}
		q, err := connectQueueWithRetry(ctx, cfg)
		if err != nil {
			return err
		}
		defer q.Close()

		ingest := &usecase.IngestUsecase{Repo: repo, Queue: q}
		agent := &usecase.AgentUsecase{Repo: repo, Queue: q, RegistrationToken: cfg.AgentRegistrationToken}
		search := &usecase.SearchUsecase{Repo: repo}

		if settings, err := usecase.LoadSettings(ctx, repo); err == nil && settings.AIDimension > 0 {
			if _, err := repo.EnsureEmbeddingDimension(ctx, settings.AIDimension); err != nil {
				slog.Warn("embedding dimension check failed", "err", err)
			}
		}

		startTaskReaper(ctx, repo)

		srv := handler.NewServer(repo, ingest, agent, search)
		go func() {
			<-ctx.Done()
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := srv.Echo.Shutdown(shutdownCtx); err != nil {
				slog.Warn("server shutdown failed", "err", err)
			}
		}()
		if err := srv.Echo.Start(cfg.HTTPAddr); err != nil && !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	},
}

func init() {
	serverCmd.Flags().String("config", "", "Path to config file (overrides CONFIG_FILE)")
	serverCmd.Flags().String("http-addr", "", "HTTP listen address")
	serverCmd.Flags().String("database-url", "", "Database connection string")
	serverCmd.Flags().String("nats-url", "", "NATS connection string")
	serverCmd.Flags().String("agent-registration-token", "", "Agent registration token")
	serverCmd.Flags().String("log-level", "", "Log level: debug|info|warn|error")
	serverCmd.Flags().String("log-format", "", "Log format: text|json")
}

func startTaskReaper(ctx context.Context, repo *repository.Repository) {
	if repo == nil {
		return
	}
	go func() {
		ticker := time.NewTicker(1 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				_, _ = repo.ResetStaleTasks(ctx, 3*time.Hour)
			}
		}
	}()
}

func connectQueueWithRetry(ctx context.Context, cfg config.Config) (*queue.Queue, error) {
	backoff := 2 * time.Second
	const maxBackoff = time.Minute
	for {
		q, err := queue.New(cfg.NatsURL)
		if err == nil {
			return q, nil
		}
		slog.Warn("nats connect failed, retrying", "err", err, "retry_in", backoff)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(backoff):
		}
		backoff *= 2
		if backoff > maxBackoff {
			backoff = maxBackoff
		}
	}
}

func connectDatabaseWithRetry(ctx context.Context, cfg config.Config) (*bun.DB, error) {
	backoff := 2 * time.Second
	const maxBackoff = time.Minute
	for {
		database := db.New(cfg.DatabaseURL)
		if err := database.PingContext(ctx); err == nil {
			return database, nil
		} else {
			_ = database.Close()
			slog.Warn("database connect failed, retrying", "err", err, "retry_in", backoff)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(backoff):
		}
		backoff *= 2
		if backoff > maxBackoff {
			backoff = maxBackoff
		}
	}
}
