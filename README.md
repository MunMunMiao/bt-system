# bt-system

Go implementation of the BT resource indexing/publishing system described in `a.md`.

## Quick start

1. Create the database schema:

```sh
psql "$DATABASE_URL" -f migrations/001_init.sql
# If upgrading from an older schema:
psql "$DATABASE_URL" -f migrations/005_align_a_md.sql
```

2. Run the API server:

```sh
HTTP_ADDR=":8080" \
DATABASE_URL="postgres://postgres:secret@localhost:5432/bt_index?sslmode=disable" \
NATS_URL="nats://127.0.0.1:4222" \
BT_AGENT_REGISTRATION_TOKEN="changeme" \
./bt-system server
```

3. Run workers (ingest + index + vectorize):

```sh
DATABASE_URL="postgres://postgres:secret@localhost:5432/bt_index?sslmode=disable" \
NATS_URL="nats://127.0.0.1:4222" \
./bt-system worker --mode all
```

4. Optional: start local dependencies:

```sh
docker compose -f docker-compose.yml up -d
```

## Build

```sh
CGO_ENABLED=0 go build -tags netgo,osusergo ./cmd/bt-system
```

## Key endpoints

- `POST /v1/search`
- `POST /v1/admin/torrents` (multipart field `torrent`, form field `meta`)
- `POST /v1/admin/magnets`
- `POST /v1/agent/register`
- `POST /v1/agent/report`
- `POST /v1/agent/metadata`
- `POST /v1/agent/heartbeat`
- `POST /v1/agent/task/result`

OpenAPI spec: `openapi/openapi.yaml`

## Environment variables

- `HTTP_ADDR`
- `DATABASE_URL`
- `NATS_URL`
- `BT_AGENT_REGISTRATION_TOKEN`
- `BT_AGENT_REGISTER_HOST`
- `BT_AGENT_REGISTER_KEY`
- `BT_AGENT_NAME`
- `BT_AGENT_HEARTBEAT`
- `BT_AGENT_DHT_ADDR`
- `BT_AGENT_PUBLIC_IP`
- `BT_AGENT_DHT_CACHE_PATH`
- `BT_AGENT_DHT_EXTRA_ADDRS`
- `BT_AGENT_BT_LISTEN_ADDR`
- `OPENAI_API_KEY`
- `LOG_LEVEL`
- `LOG_FORMAT`

## Config file (YAML)

You can use a single `config.yaml` file with top-level service sections:

```yaml
common:
  database_url: "postgres://postgres:secret@localhost:5432/bt_index?sslmode=disable"
  nats_url: "nats://127.0.0.1:4222"
  log_level: "warn"

server:
  http_addr: "0.0.0.0:8080"
  agent_registration_token: "changeme"

agent:
  register:
    host: "https://xxx.xxx.xxx"
    key: "xxxx"
  name: "edge-1"
  heartbeat: "10s"
  dht_addr: "0.0.0.0:16010"
  public_ip: "120.79.83.185"
  dht_cache_path: "/var/lib/bt-agent/dht.cache"
  dht_extra_addrs: "0.0.0.0:16008,0.0.0.0:16009"
  bt_listen_addr: ":16007,:16006"

worker:
  log_level: "info"
```

Resolution order: **flags > ENV > service section > common section > default**.
Set `CONFIG_FILE=/path/to/config.yaml` or pass `--config /path/to/config.yaml` on the subcommand.

## Behavior notes

- Agent endpoints expect a 40-char hex infohash; invalid values return 400.
- Ingest/agent enqueue failures now return errors instead of silently succeeding.
- Agent metadata fetch uses aggressive peer acquisition (frequent DHT peer pump and higher peer connection limits).
- Agent augments magnet trackers with a default public tracker list to improve peer discovery.
- `bt_listen_addr` supports a comma-separated fallback list (first available is used).
- Torrent metadata now persists `comment` and a `files` jsonb list; search and vectorization include file names.
- Detail API `GET /v1/torrents/{id}` returns torrent + files.
- Search mode `ai` uses an LLM to rewrite queries; set `ai.search_model` (and optional `ai.search_base_url`/`ai.search_api_key`) and include `ai` in `search.enabled_methods`.
