package config

import (
	"os"
	"strconv"
)

type Config struct {
	HTTPAddr               string
	DatabaseURL            string
	NatsURL                string
	NatsStream             string
	NatsSubjectIngest      string
	NatsSubjectIndex       string
	NatsSubjectVectorize   string
	NatsConsumerIngest     string
	NatsConsumerIndex      string
	NatsConsumerVectorize  string
	AgentRegistrationToken string
	MaxUploadBytes         int64
}

func Load() Config {
	return Config{
		HTTPAddr:               getEnv("HTTP_ADDR", ":8080"),
		DatabaseURL:            getEnv("DATABASE_URL", "postgres://postgres:secret@localhost:5432/bt_index?sslmode=disable"),
		NatsURL:                getEnv("NATS_URL", "nats://127.0.0.1:4222"),
		NatsStream:             getEnv("NATS_STREAM", "BT_TASKS"),
		NatsSubjectIngest:      getEnv("NATS_SUBJECT_INGEST", "magnet.ingest"),
		NatsSubjectIndex:       getEnv("NATS_SUBJECT_INDEX", "torrent.index"),
		NatsSubjectVectorize:   getEnv("NATS_SUBJECT_VECTORIZE", "torrent.vectorize"),
		NatsConsumerIngest:     getEnv("NATS_CONSUMER_INGEST", "ingest-worker"),
		NatsConsumerIndex:      getEnv("NATS_CONSUMER_INDEX", "indexer-worker"),
		NatsConsumerVectorize:  getEnv("NATS_CONSUMER_VECTORIZE", "ai-worker"),
		AgentRegistrationToken: getEnv("AGENT_REGISTRATION_TOKEN", ""),
		MaxUploadBytes:         getEnvInt64("MAX_UPLOAD_BYTES", 10*1024*1024),
	}
}

func getEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func getEnvInt64(key string, fallback int64) int64 {
	if v := os.Getenv(key); v != "" {
		if parsed, err := strconv.ParseInt(v, 10, 64); err == nil {
			return parsed
		}
	}
	return fallback
}
