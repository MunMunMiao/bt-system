package queue

const (
	DefaultStream            = "BT_TASKS"
	DefaultSubjectIngest     = "magnet.ingest"
	DefaultSubjectIndex      = "torrent.index"
	DefaultSubjectVectorize  = "torrent.vectorize"
	DefaultConsumerIngest    = "ingest-worker"
	DefaultConsumerIndex     = "indexer-worker"
	DefaultConsumerVectorize = "ai-worker"
)
