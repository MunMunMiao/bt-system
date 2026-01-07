package cli

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"github.com/spf13/cobra"

	"bt-system/internal/ai"
	"bt-system/internal/config"
	"bt-system/internal/db"
	"bt-system/internal/model"
	"bt-system/internal/queue"
	"bt-system/internal/repository"
	"bt-system/internal/usecase"
)

var workerMode string

var workerCmd = &cobra.Command{
	Use:   "worker",
	Short: "Start a worker (ingest, index, vectorize)",
	RunE: func(cmd *cobra.Command, args []string) error {
		cfg := config.Load()
		database := db.New(cfg.DatabaseURL)
		repo := repository.New(database)
		q, err := queue.New(cfg.NatsURL, cfg.NatsStream, cfg.NatsSubjectIngest, cfg.NatsSubjectIndex, cfg.NatsSubjectVectorize)
		if err != nil {
			return err
		}
		defer q.Close()

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		handleSignals(cancel)

		if err := q.EnsureStream(ctx); err != nil {
			return err
		}

		modes := parseModes(workerMode)
		if modes["vectorize"] {
			settings, err := usecase.LoadSettings(ctx, repo)
			if err == nil && settings.AIEnabled {
				if _, err := repo.EnsureEmbeddingDimension(ctx, settings.AIDimension); err != nil {
					log.Printf("embedding dimension check failed: %v", err)
				}
				maybeBackfillVectors(ctx, repo, q)
				go embeddingWatcher(ctx, repo, q)
			}
		}

		if modes["ingest"] {
			if err := ensureConsumer(q, cfg.NatsStream, cfg.NatsConsumerIngest, cfg.NatsSubjectIngest); err != nil {
				return err
			}
			go runIngestWorker(ctx, repo, q, cfg)
		}
		if modes["index"] {
			if err := ensureConsumer(q, cfg.NatsStream, cfg.NatsConsumerIndex, cfg.NatsSubjectIndex); err != nil {
				return err
			}
			go runIndexWorker(ctx, repo, q, cfg)
		}
		if modes["vectorize"] {
			if err := ensureConsumer(q, cfg.NatsStream, cfg.NatsConsumerVectorize, cfg.NatsSubjectVectorize); err != nil {
				return err
			}
			go runVectorWorker(ctx, repo, q, cfg)
		}

		<-ctx.Done()
		return nil
	},
}

func init() {
	workerCmd.Flags().StringVar(&workerMode, "mode", "index", "Worker mode: ingest|index|vectorize|all")
}

func parseModes(mode string) map[string]bool {
	result := map[string]bool{"ingest": false, "index": false, "vectorize": false}
	mode = strings.TrimSpace(strings.ToLower(mode))
	if mode == "" || mode == "index" {
		result["index"] = true
		return result
	}
	if mode == "all" {
		result["ingest"] = true
		result["index"] = true
		result["vectorize"] = true
		return result
	}
	for _, part := range strings.Split(mode, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		result[part] = true
	}
	return result
}

func runIngestWorker(ctx context.Context, repo *repository.Repository, q *queue.Queue, cfg config.Config) {
	if cfg.NatsSubjectIngest == "" {
		log.Printf("ingest subject not configured")
		return
	}
	sub, err := q.JS.PullSubscribe(cfg.NatsSubjectIngest, cfg.NatsConsumerIngest, nats.BindStream(cfg.NatsStream))
	if err != nil {
		log.Printf("ingest subscribe error: %v", err)
		return
	}
	log.Printf("ingest worker started on %s", cfg.NatsSubjectIngest)
	for {
		if ctx.Err() != nil {
			return
		}
		msgs, err := sub.Fetch(10, nats.MaxWait(2*time.Second))
		if err != nil {
			if errors.Is(err, nats.ErrTimeout) {
				continue
			}
			log.Printf("ingest fetch error: %v", err)
			return
		}
		for _, msg := range msgs {
			if err := handleIngestMessage(ctx, repo, msg); err != nil {
				log.Printf("ingest failed: %v", err)
				_ = msg.Nak()
				continue
			}
			_ = msg.Ack()
		}
	}
}

func handleIngestMessage(ctx context.Context, repo *repository.Repository, msg *nats.Msg) error {
	var task queue.IngestTask
	if err := json.Unmarshal(msg.Data, &task); err != nil {
		_ = msg.Term()
		return err
	}
	if task.InfoHash == "" {
		_ = msg.Term()
		return errors.New("missing infohash")
	}
	infohashBytes, err := hex.DecodeString(task.InfoHash)
	if err != nil {
		_ = msg.Term()
		return err
	}
	existing, err := repo.GetTorrentByInfohash(ctx, infohashBytes)
	if err == nil {
		if existing.Status == "ready" && len(existing.RawFile) > 0 {
			return nil
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	} else {
		_, _, err = repo.EnsureTorrentPending(ctx, infohashBytes, task.InfoHash, nil)
		if err != nil {
			return err
		}
	}
	pending, err := repo.HasPendingMetadataTask(ctx, task.InfoHash)
	if err != nil {
		return err
	}
	if pending {
		return nil
	}
	payload, _ := json.Marshal(map[string]string{"infohash": task.InfoHash})
	return repo.CreateAgentTask(ctx, &model.AgentTask{
		Type:    "fetch_metadata",
		Payload: payload,
		Status:  "pending",
	})
}

func runIndexWorker(ctx context.Context, repo *repository.Repository, q *queue.Queue, cfg config.Config) {
	if cfg.NatsSubjectIndex == "" {
		log.Printf("index subject not configured")
		return
	}
	sub, err := q.JS.PullSubscribe(cfg.NatsSubjectIndex, cfg.NatsConsumerIndex, nats.BindStream(cfg.NatsStream))
	if err != nil {
		log.Printf("index subscribe error: %v", err)
		return
	}
	indexer := &usecase.IndexerUsecase{Repo: repo}
	log.Printf("index worker started on %s", cfg.NatsSubjectIndex)
	for {
		if ctx.Err() != nil {
			return
		}
		msgs, err := sub.Fetch(10, nats.MaxWait(2*time.Second))
		if err != nil {
			if errors.Is(err, nats.ErrTimeout) {
				continue
			}
			log.Printf("index fetch error: %v", err)
			return
		}
		for _, msg := range msgs {
			if err := handleIndexMessage(ctx, repo, q, indexer, msg); err != nil {
				log.Printf("index failed: %v", err)
				_ = msg.Nak()
				continue
			}
			_ = msg.Ack()
		}
	}
}

func handleIndexMessage(ctx context.Context, repo *repository.Repository, q *queue.Queue, indexer *usecase.IndexerUsecase, msg *nats.Msg) error {
	var task queue.IndexTask
	if err := json.Unmarshal(msg.Data, &task); err != nil {
		_ = msg.Term()
		return err
	}
	if task.TorrentID == "" {
		_ = msg.Term()
		return errors.New("missing torrent_id")
	}
	torrentID, err := uuid.Parse(task.TorrentID)
	if err != nil {
		_ = msg.Term()
		return err
	}
	if err := indexer.Index(ctx, torrentID); err != nil {
		return err
	}
	settings, err := usecase.LoadSettings(ctx, repo)
	if err != nil {
		return nil
	}
	if settings.AIEnabled {
		_ = q.PublishVectorize(ctx, queue.VectorizeTask{Type: "vectorize_torrent", TorrentID: torrentID.String(), Attempt: 1})
	}
	return nil
}

func runVectorWorker(ctx context.Context, repo *repository.Repository, q *queue.Queue, cfg config.Config) {
	if cfg.NatsSubjectVectorize == "" {
		log.Printf("vectorize subject not configured")
		return
	}
	sub, err := q.JS.PullSubscribe(cfg.NatsSubjectVectorize, cfg.NatsConsumerVectorize, nats.BindStream(cfg.NatsStream))
	if err != nil {
		log.Printf("vectorize subscribe error: %v", err)
		return
	}
	log.Printf("vectorize worker started on %s", cfg.NatsSubjectVectorize)
	for {
		if ctx.Err() != nil {
			return
		}
		msgs, err := sub.Fetch(5, nats.MaxWait(2*time.Second))
		if err != nil {
			if errors.Is(err, nats.ErrTimeout) {
				continue
			}
			log.Printf("vectorize fetch error: %v", err)
			return
		}
		for _, msg := range msgs {
			if err := handleVectorMessage(ctx, repo, msg); err != nil {
				log.Printf("vectorize failed: %v", err)
				_ = msg.Nak()
				continue
			}
			_ = msg.Ack()
		}
	}
}

func handleVectorMessage(ctx context.Context, repo *repository.Repository, msg *nats.Msg) error {
	var task queue.VectorizeTask
	if err := json.Unmarshal(msg.Data, &task); err != nil {
		_ = msg.Term()
		return err
	}
	if task.TorrentID == "" {
		_ = msg.Term()
		return errors.New("missing torrent_id")
	}
	settings, err := usecase.LoadSettings(ctx, repo)
	if err != nil {
		return err
	}
	if !settings.AIEnabled {
		return nil
	}
	if settings.AIProvider != "openai" || settings.AIAPIKey == "" {
		return errors.New("ai provider not configured")
	}
	id, err := uuid.Parse(task.TorrentID)
	if err != nil {
		_ = msg.Term()
		return err
	}
	client := ai.NewOpenAIClient(settings.AIAPIKey, settings.AIBaseURL, settings.AIModel)
	vectorize := &usecase.VectorizeUsecase{Repo: repo, AI: client}
	return vectorize.Vectorize(ctx, id)
}

func maybeBackfillVectors(ctx context.Context, repo *repository.Repository, q *queue.Queue) {
	settings, err := usecase.LoadSettings(ctx, repo)
	if err != nil || !settings.AIEnabled {
		return
	}
	ids, err := repo.ListTorrentsMissingEmbedding(ctx, 200)
	if err != nil {
		return
	}
	for _, id := range ids {
		_ = q.PublishVectorize(ctx, queue.VectorizeTask{Type: "vectorize_torrent", TorrentID: id.String(), Attempt: 1})
	}
}

func embeddingWatcher(ctx context.Context, repo *repository.Repository, q *queue.Queue) {
	ticker := time.NewTicker(1 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			settings, err := usecase.LoadSettings(ctx, repo)
			if err != nil || !settings.AIEnabled {
				continue
			}
			changed, err := repo.EnsureEmbeddingDimension(ctx, settings.AIDimension)
			if err != nil {
				log.Printf("embedding dimension check failed: %v", err)
				continue
			}
			if changed {
				maybeBackfillVectors(ctx, repo, q)
			}
		}
	}
}

func ensureConsumer(q *queue.Queue, stream, durable, subject string) error {
	if durable == "" {
		return nil
	}
	if _, err := q.JS.ConsumerInfo(stream, durable); err == nil {
		return nil
	} else if !errors.Is(err, nats.ErrConsumerNotFound) {
		return err
	}
	_, err := q.JS.AddConsumer(stream, &nats.ConsumerConfig{
		Durable:       durable,
		AckPolicy:     nats.AckExplicitPolicy,
		AckWait:       30 * time.Second,
		FilterSubject: subject,
	})
	return err
}

func handleSignals(cancel context.CancelFunc) {
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sigs
		cancel()
	}()
}
