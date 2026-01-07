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
AGENT_REGISTRATION_TOKEN="changeme" \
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
- `NATS_STREAM`
- `NATS_SUBJECT_INGEST`
- `NATS_SUBJECT_INDEX`
- `NATS_SUBJECT_VECTORIZE`
- `NATS_CONSUMER_INGEST`
- `NATS_CONSUMER_INDEX`
- `NATS_CONSUMER_VECTORIZE`
- `AGENT_REGISTRATION_TOKEN`
- `OPENAI_API_KEY`
- `MAX_UPLOAD_BYTES`
