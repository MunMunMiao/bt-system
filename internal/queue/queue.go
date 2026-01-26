package queue

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/nats-io/nats.go"
)

type Queue struct {
	Conn             *nats.Conn
	JS               nats.JetStreamContext
	Stream           string
	SubjectIngest    string
	SubjectIndex     string
	SubjectVectorize string
}

func New(url string) (*Queue, error) {
	nc, err := nats.Connect(
		url,
		nats.MaxReconnects(-1),
		nats.ReconnectWait(2*time.Second),
	)
	if err != nil {
		return nil, err
	}
	js, err := nc.JetStream()
	if err != nil {
		nc.Close()
		return nil, err
	}
	return &Queue{
		Conn:             nc,
		JS:               js,
		Stream:           DefaultStream,
		SubjectIngest:    DefaultSubjectIngest,
		SubjectIndex:     DefaultSubjectIndex,
		SubjectVectorize: DefaultSubjectVectorize,
	}, nil
}

func (q *Queue) Close() {
	if q.Conn != nil {
		q.Conn.Close()
	}
}

func (q *Queue) EnsureStream(ctx context.Context) error {
	_, err := q.JS.StreamInfo(q.Stream)
	if err == nil {
		return nil
	}
	if !errors.Is(err, nats.ErrStreamNotFound) {
		return err
	}
	subjects := []string{}
	if q.SubjectIngest != "" {
		subjects = append(subjects, q.SubjectIngest)
	}
	if q.SubjectIndex != "" {
		subjects = append(subjects, q.SubjectIndex)
	}
	if q.SubjectVectorize != "" {
		subjects = append(subjects, q.SubjectVectorize)
	}
	_, err = q.JS.AddStream(&nats.StreamConfig{
		Name:      q.Stream,
		Subjects:  subjects,
		Retention: nats.WorkQueuePolicy,
	})
	return err
}

func (q *Queue) PublishIngest(ctx context.Context, task IngestTask) error {
	if task.Type == "" {
		task.Type = "magnet_ingest"
	}
	payload, err := json.Marshal(task)
	if err != nil {
		return err
	}
	_, err = q.JS.Publish(q.SubjectIngest, payload, nats.Context(ctx))
	return err
}

func (q *Queue) PublishIndex(ctx context.Context, task IndexTask) error {
	if task.Type == "" {
		task.Type = "index_torrent"
	}
	payload, err := json.Marshal(task)
	if err != nil {
		return err
	}
	_, err = q.JS.Publish(q.SubjectIndex, payload, nats.Context(ctx))
	return err
}

func (q *Queue) PublishVectorize(ctx context.Context, task VectorizeTask) error {
	if task.Type == "" {
		task.Type = "vectorize_torrent"
	}
	payload, err := json.Marshal(task)
	if err != nil {
		return err
	}
	_, err = q.JS.Publish(q.SubjectVectorize, payload, nats.Context(ctx))
	return err
}
