CREATE EXTENSION IF NOT EXISTS pgcrypto;
CREATE EXTENSION IF NOT EXISTS pg_trgm;
CREATE EXTENSION IF NOT EXISTS vector;

CREATE TABLE IF NOT EXISTS torrents (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    infohash bytea UNIQUE NOT NULL,
    name text NOT NULL,
    description text NULL,
    total_size bigint NOT NULL DEFAULT 0,
    file_count int NOT NULL DEFAULT 0,
    status text NOT NULL DEFAULT 'pending',
    raw_file bytea NULL,
    embedding vector(1536) NULL,
    created_at timestamptz NOT NULL DEFAULT current_timestamp,
    updated_at timestamptz NOT NULL DEFAULT current_timestamp
);

CREATE INDEX IF NOT EXISTS torrents_created_at_idx ON torrents(created_at);
CREATE INDEX IF NOT EXISTS torrents_total_size_idx ON torrents(total_size);
CREATE INDEX IF NOT EXISTS torrents_fts_idx ON torrents USING gin (to_tsvector('simple', translate(name, '._-/', '    ') || ' ' || translate(coalesce(description,''), '._-/', '    ')));
CREATE INDEX IF NOT EXISTS torrents_name_trgm_idx ON torrents USING gin (name gin_trgm_ops);
CREATE INDEX IF NOT EXISTS torrents_embedding_idx ON torrents USING hnsw (embedding vector_cosine_ops);

CREATE TABLE IF NOT EXISTS torrent_files (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    torrent_id uuid NOT NULL REFERENCES torrents(id) ON DELETE CASCADE,
    idx int NOT NULL,
    path text NOT NULL,
    size bigint NOT NULL
);

CREATE INDEX IF NOT EXISTS torrent_files_torrent_idx ON torrent_files(torrent_id);

CREATE TABLE IF NOT EXISTS agents (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    device_id text UNIQUE NOT NULL,
    name text NOT NULL,
    region text NULL,
    host_info jsonb NULL,
    session_key text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT current_timestamp,
    updated_at timestamptz NOT NULL DEFAULT current_timestamp,
    last_seen_at timestamptz NULL
);

CREATE INDEX IF NOT EXISTS agents_session_key_idx ON agents(session_key);

CREATE TABLE IF NOT EXISTS bootstrap_nodes (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    address text UNIQUE NOT NULL,
    is_active boolean NOT NULL DEFAULT true
);

CREATE TABLE IF NOT EXISTS system_settings (
    key text PRIMARY KEY,
    value text NOT NULL,
    encrypted boolean NOT NULL DEFAULT false,
    updated_at timestamptz NOT NULL DEFAULT current_timestamp
);

INSERT INTO system_settings (key, value, encrypted)
VALUES
    ('search.enabled_methods', 'fts', false),
    ('search.default_mode', 'fts', false),
    ('ai.enabled', 'false', false),
    ('ai.provider', 'openai', false),
    ('ai.base_url', 'https://api.openai.com/v1', false),
    ('ai.model', 'text-embedding-3-small', false),
    ('ai.dimension', '1536', false)
ON CONFLICT (key) DO NOTHING;

CREATE TABLE IF NOT EXISTS agent_tasks (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    agent_id uuid NULL,
    type text NOT NULL,
    payload jsonb NOT NULL,
    status text NOT NULL DEFAULT 'pending',
    created_at timestamptz NOT NULL DEFAULT current_timestamp,
    started_at timestamptz NULL,
    completed_at timestamptz NULL,
    error_message text NULL
);

CREATE INDEX IF NOT EXISTS agent_tasks_status_idx ON agent_tasks(status);
CREATE INDEX IF NOT EXISTS agent_tasks_agent_idx ON agent_tasks(agent_id);
