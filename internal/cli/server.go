package cli

import (
	"context"
	"log"
	"time"

	"github.com/spf13/cobra"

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
		cfg := config.Load()
		database := db.New(cfg.DatabaseURL)
		repo := repository.New(database)

		var q *queue.Queue
		queueConn, err := queue.New(cfg.NatsURL, cfg.NatsStream, cfg.NatsSubjectIngest, cfg.NatsSubjectIndex, cfg.NatsSubjectVectorize)
		if err != nil {
			log.Printf("nats disabled: %v", err)
		} else {
			q = queueConn
		}

		ingest := &usecase.IngestUsecase{Repo: repo, Queue: q}
		agent := &usecase.AgentUsecase{Repo: repo, Queue: q, RegistrationToken: cfg.AgentRegistrationToken}
		search := &usecase.SearchUsecase{Repo: repo}

		if settings, err := usecase.LoadSettings(context.Background(), repo); err == nil && settings.AIDimension > 0 {
			if _, err := repo.EnsureEmbeddingDimension(context.Background(), settings.AIDimension); err != nil {
				log.Printf("embedding dimension check failed: %v", err)
			}
		}

		startTaskReaper(repo)

		srv := handler.NewServer(cfg, repo, ingest, agent, search)
		return srv.Echo.Start(cfg.HTTPAddr)
	},
}

func startTaskReaper(repo *repository.Repository) {
	if repo == nil {
		return
	}
	go func() {
		ticker := time.NewTicker(1 * time.Minute)
		defer ticker.Stop()
		for range ticker.C {
			_, _ = repo.ResetStaleTasks(context.Background(), 10*time.Minute)
		}
	}()
}
