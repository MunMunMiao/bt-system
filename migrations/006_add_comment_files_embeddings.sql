ALTER TABLE torrents ADD COLUMN IF NOT EXISTS comment text NULL;
ALTER TABLE torrents ADD COLUMN IF NOT EXISTS files jsonb NOT NULL DEFAULT '[]'::jsonb;

DROP INDEX IF EXISTS torrents_fts_idx;
CREATE INDEX IF NOT EXISTS torrents_fts_idx ON torrents USING gin (
    (
        to_tsvector('simple',
            translate(name, '._-/', '    ')
            || ' ' || translate(coalesce(description,''), '._-/', '    ')
            || ' ' || translate(coalesce(comment,''), '._-/', '    ')
        )
        || jsonb_to_tsvector('simple', coalesce(files, '[]'::jsonb), '["string"]')
    )
);

CREATE TABLE IF NOT EXISTS torrent_embeddings (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    torrent_id uuid NOT NULL REFERENCES torrents(id) ON DELETE CASCADE,
    chunk_index int NOT NULL,
    chunk_hash text NOT NULL,
    chunk_text text NOT NULL,
    embedding vector(1536) NULL,
    created_at timestamptz NOT NULL DEFAULT current_timestamp,
    updated_at timestamptz NOT NULL DEFAULT current_timestamp
);

CREATE INDEX IF NOT EXISTS torrent_embeddings_torrent_idx ON torrent_embeddings(torrent_id);
CREATE UNIQUE INDEX IF NOT EXISTS torrent_embeddings_chunk_idx ON torrent_embeddings(torrent_id, chunk_hash);
CREATE INDEX IF NOT EXISTS torrent_embeddings_embedding_idx ON torrent_embeddings USING hnsw (embedding vector_cosine_ops);
