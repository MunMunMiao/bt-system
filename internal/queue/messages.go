package queue

type IngestTask struct {
	Type        string   `json:"type"`
	InfoHash    string   `json:"infohash"`
	Trackers    []string `json:"trackers,omitempty"`
	Source      string   `json:"source,omitempty"`
	RequestedAt string   `json:"requested_at,omitempty"`
}

type IndexTask struct {
	Type      string `json:"type"`
	TorrentID string `json:"torrent_id"`
	Attempt   int    `json:"attempt"`
	TraceID   string `json:"trace_id,omitempty"`
}

type VectorizeTask struct {
	Type      string `json:"type"`
	TorrentID string `json:"torrent_id"`
	Attempt   int    `json:"attempt"`
}
