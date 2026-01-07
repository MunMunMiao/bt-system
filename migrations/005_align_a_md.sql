CREATE EXTENSION IF NOT EXISTS pgcrypto;
CREATE EXTENSION IF NOT EXISTS pg_trgm;
CREATE EXTENSION IF NOT EXISTS vector;

ALTER TABLE torrents
    DROP COLUMN IF EXISTS visibility,
    DROP COLUMN IF EXISTS license,
    DROP COLUMN IF EXISTS publisher_id,
    DROP COLUMN IF EXISTS torrent_object_key;

ALTER TABLE torrents ADD COLUMN IF NOT EXISTS raw_file BYTEA;
ALTER TABLE torrents ADD COLUMN IF NOT EXISTS embedding VECTOR(1536);

DROP INDEX IF EXISTS torrents_fts_idx;
CREATE INDEX IF NOT EXISTS torrents_fts_idx
    ON torrents USING gin (to_tsvector('simple', translate(name, '._-/', '    ') || ' ' || translate(coalesce(description,''), '._-/', '    ')));
CREATE INDEX IF NOT EXISTS torrents_name_trgm_idx ON torrents USING gin (name gin_trgm_ops);
CREATE INDEX IF NOT EXISTS torrents_embedding_idx ON torrents USING hnsw (embedding vector_cosine_ops);

DROP TABLE IF EXISTS torrent_tags;
DROP TABLE IF EXISTS tags;
DROP TABLE IF EXISTS audit_logs;
DROP TABLE IF EXISTS torrent_health;

DROP TABLE IF EXISTS agents;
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
