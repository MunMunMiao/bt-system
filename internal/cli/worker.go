package cli

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"github.com/spf13/cobra"

	"bt-system/internal/ai"
	"bt-system/internal/config"
	"bt-system/internal/queue"
	"bt-system/internal/repository"
	"bt-system/internal/usecase"
)

var workerMode string

var errVectorizeDisabled = errors.New("vectorize disabled")
var errVectorizeMisconfigured = errors.New("vectorize misconfigured")

type workerCounters struct {
	ingestOK   atomic.Int64
	ingestFail atomic.Int64
	indexOK    atomic.Int64
	indexFail  atomic.Int64
	vectorOK   atomic.Int64
	vectorFail atomic.Int64
	vectorSkip atomic.Int64
}

var workerStats workerCounters

var workerCmd = &cobra.Command{
	Use:   "worker",
	Short: "Start a worker (ingest, index, vectorize)",
	RunE: func(cmd *cobra.Command, args []string) error {
		cfg := config.Load("worker", cmd.Flags())
		if !cfg.DatabaseConfigured {
			return errors.New("database configuration missing: set DATABASE_URL or config.common.database_url/worker.database_url")
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		handleSignals(cancel)
		database, err := connectDatabaseWithRetry(ctx, cfg)
		if err != nil {
			return err
		}
		repo := repository.New(database)
		if !cfg.NatsConfigured {
			return errors.New("nats configuration missing: set NATS_URL or config.common.nats_url/worker.nats_url")
		}
		q, err := connectQueueWithRetry(ctx, cfg)
		if err != nil {
			return err
		}
		defer q.Close()

		if err := q.EnsureStream(ctx); err != nil {
			return err
		}

		modes, err := parseModes(workerMode)
		if err != nil {
			return err
		}
		if modes["vectorize"] {
			settings, err := usecase.LoadSettings(ctx, repo)
			if err != nil {
				return err
			}
			if settings.AIEnabled {
				if _, err := repo.EnsureEmbeddingDimension(ctx, settings.AIDimension); err != nil {
					slog.Warn("embedding dimension check failed", "err", err)
				}
				maybeBackfillVectors(ctx, repo, q)
				go embeddingWatcher(ctx, repo, q)
			} else {
				slog.Warn("vectorize worker running: ai.enabled is false")
			}
		}

		if modes["ingest"] {
			if err := ensureConsumer(q, queue.DefaultStream, queue.DefaultConsumerIngest, queue.DefaultSubjectIngest); err != nil {
				return err
			}
			go runIngestWorker(ctx, repo, q, cfg)
		}
		if modes["index"] {
			if err := ensureConsumer(q, queue.DefaultStream, queue.DefaultConsumerIndex, queue.DefaultSubjectIndex); err != nil {
				return err
			}
			go runIndexWorker(ctx, repo, q, cfg)
		}
		if modes["vectorize"] {
			if err := ensureConsumer(q, queue.DefaultStream, queue.DefaultConsumerVectorize, queue.DefaultSubjectVectorize); err != nil {
				return err
			}
			go runVectorWorker(ctx, repo, q, cfg)
		}
		go logWorkerSummary(ctx, modes, time.Now())

		<-ctx.Done()
		return nil
	},
}

func init() {
	workerCmd.Flags().String("config", "", "Path to config file (overrides CONFIG_FILE)")
	workerCmd.Flags().String("database-url", "", "Database connection string")
	workerCmd.Flags().String("nats-url", "", "NATS connection string")
	workerCmd.Flags().String("log-level", "", "Log level: debug|info|warn|error")
	workerCmd.Flags().String("log-format", "", "Log format: text|json")
	workerCmd.Flags().StringVar(&workerMode, "mode", "index", "Worker mode: ingest|index|vectorize|all")
}

func parseModes(mode string) (map[string]bool, error) {
	result := map[string]bool{"ingest": false, "index": false, "vectorize": false}
	mode = strings.TrimSpace(strings.ToLower(mode))
	if mode == "" || mode == "index" {
		result["index"] = true
		return result, nil
	}
	if mode == "all" {
		result["ingest"] = true
		result["index"] = true
		result["vectorize"] = true
		return result, nil
	}
	for _, part := range strings.Split(mode, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if _, ok := result[part]; !ok {
			return nil, fmt.Errorf("unknown worker mode: %s", part)
		}
		result[part] = true
	}
	if !result["ingest"] && !result["index"] && !result["vectorize"] {
		return nil, errors.New("worker mode is empty")
	}
	return result, nil
}

func logWorkerSummary(ctx context.Context, modes map[string]bool, start time.Time) {
	ticker := time.NewTicker(1 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			slog.Info("worker summary",
				"uptime_seconds", int(time.Since(start).Seconds()),
				"ingest_enabled", modes["ingest"],
				"index_enabled", modes["index"],
				"vector_enabled", modes["vectorize"],
				"ingest_ok", workerStats.ingestOK.Load(),
				"ingest_fail", workerStats.ingestFail.Load(),
				"index_ok", workerStats.indexOK.Load(),
				"index_fail", workerStats.indexFail.Load(),
				"vector_ok", workerStats.vectorOK.Load(),
				"vector_fail", workerStats.vectorFail.Load(),
				"vector_skip", workerStats.vectorSkip.Load(),
			)
		}
	}
}

func runIngestWorker(ctx context.Context, repo *repository.Repository, q *queue.Queue, cfg config.Config) {
	backoff := 2 * time.Second
	for {
		if ctx.Err() != nil {
			return
		}
		sub, err := q.JS.PullSubscribe(queue.DefaultSubjectIngest, queue.DefaultConsumerIngest, nats.BindStream(queue.DefaultStream))
		if err != nil {
			slog.Error("ingest subscribe error", "err", err)
			if !sleepWithContext(ctx, backoff) {
				return
			}
			backoff = nextBackoff(backoff)
			continue
		}
		backoff = 2 * time.Second
		slog.Info("ingest worker started", "subject", queue.DefaultSubjectIngest)
		for {
			if ctx.Err() != nil {
				_ = sub.Unsubscribe()
				return
			}
			msgs, err := sub.Fetch(10, nats.MaxWait(2*time.Second))
			if err != nil {
				if errors.Is(err, nats.ErrTimeout) {
					continue
				}
				slog.Error("ingest fetch error", "err", err)
				_ = sub.Unsubscribe()
				break
			}
			for _, msg := range msgs {
				if err := handleIngestMessage(ctx, repo, msg); err != nil {
					slog.Error("ingest failed", "err", err)
					workerStats.ingestFail.Add(1)
					_ = msg.Nak()
					continue
				}
				workerStats.ingestOK.Add(1)
				_ = msg.Ack()
			}
		}
		if !sleepWithContext(ctx, backoff) {
			return
		}
		backoff = nextBackoff(backoff)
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
	if len(task.InfoHash) != 40 {
		_ = msg.Term()
		return errors.New("invalid infohash")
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
	_, err = repo.EnsureMetadataTask(ctx, task.InfoHash, task.Trackers)
	return err
}

func runIndexWorker(ctx context.Context, repo *repository.Repository, q *queue.Queue, cfg config.Config) {
	indexer := &usecase.IndexerUsecase{Repo: repo}
	backoff := 2 * time.Second
	for {
		if ctx.Err() != nil {
			return
		}
		sub, err := q.JS.PullSubscribe(queue.DefaultSubjectIndex, queue.DefaultConsumerIndex, nats.BindStream(queue.DefaultStream))
		if err != nil {
			slog.Error("index subscribe error", "err", err)
			if !sleepWithContext(ctx, backoff) {
				return
			}
			backoff = nextBackoff(backoff)
			continue
		}
		backoff = 2 * time.Second
		slog.Info("index worker started", "subject", queue.DefaultSubjectIndex)
		for {
			if ctx.Err() != nil {
				_ = sub.Unsubscribe()
				return
			}
			msgs, err := sub.Fetch(10, nats.MaxWait(2*time.Second))
			if err != nil {
				if errors.Is(err, nats.ErrTimeout) {
					continue
				}
				slog.Error("index fetch error", "err", err)
				_ = sub.Unsubscribe()
				break
			}
			for _, msg := range msgs {
				if err := handleIndexMessage(ctx, repo, q, indexer, msg); err != nil {
					slog.Error("index failed", "err", err)
					workerStats.indexFail.Add(1)
					_ = msg.Nak()
					continue
				}
				workerStats.indexOK.Add(1)
				_ = msg.Ack()
			}
		}
		if !sleepWithContext(ctx, backoff) {
			return
		}
		backoff = nextBackoff(backoff)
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
	return nil
}

func runVectorWorker(ctx context.Context, repo *repository.Repository, q *queue.Queue, cfg config.Config) {
	backoff := 2 * time.Second
	for {
		if ctx.Err() != nil {
			return
		}
		sub, err := q.JS.PullSubscribe(queue.DefaultSubjectVectorize, queue.DefaultConsumerVectorize, nats.BindStream(queue.DefaultStream))
		if err != nil {
			slog.Error("vectorize subscribe error", "err", err)
			if !sleepWithContext(ctx, backoff) {
				return
			}
			backoff = nextBackoff(backoff)
			continue
		}
		backoff = 2 * time.Second
		slog.Info("vectorize worker started", "subject", queue.DefaultSubjectVectorize)
		for {
			if ctx.Err() != nil {
				_ = sub.Unsubscribe()
				return
			}
			msgs, err := sub.Fetch(5, nats.MaxWait(2*time.Second))
			if err != nil {
				if errors.Is(err, nats.ErrTimeout) {
					continue
				}
				slog.Error("vectorize fetch error", "err", err)
				_ = sub.Unsubscribe()
				break
			}
			for _, msg := range msgs {
				if err := handleVectorMessage(ctx, repo, msg); err != nil {
					switch {
					case errors.Is(err, errVectorizeDisabled), errors.Is(err, errVectorizeMisconfigured):
						slog.Warn("vectorize skipped", "err", err)
						workerStats.vectorSkip.Add(1)
						_ = msg.Term()
					default:
						slog.Error("vectorize failed", "err", err)
						workerStats.vectorFail.Add(1)
						_ = msg.Nak()
					}
					continue
				}
				workerStats.vectorOK.Add(1)
				_ = msg.Ack()
			}
		}
		if !sleepWithContext(ctx, backoff) {
			return
		}
		backoff = nextBackoff(backoff)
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
	if !settings.AIEnabled || !settings.MethodEnabled("vector") {
		return errVectorizeDisabled
	}
	if settings.AIProvider != "openai" || settings.AIAPIKey == "" {
		return errVectorizeMisconfigured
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
				slog.Warn("embedding dimension check failed", "err", err)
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

func sleepWithContext(ctx context.Context, wait time.Duration) bool {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func nextBackoff(current time.Duration) time.Duration {
	next := current * 2
	if next > time.Minute {
		return time.Minute
	}
	return next
}
