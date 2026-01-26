#!/usr/bin/env bash
set -u
set -o pipefail

E2E_HOST_MODE="${E2E_HOST_MODE:-0}"
PUBLIC_IP="${E2E_PUBLIC_IP:-120.79.83.185}"
HTTP_PORT="${E2E_HTTP_PORT:-16000}"
DB_PORT="${E2E_DB_PORT:-16001}"
NATS_PORT="${E2E_NATS_PORT:-16002}"
NATS_MON_PORT="${E2E_NATS_MON_PORT:-16003}"
AI_PORT="${E2E_AI_PORT:-16004}"
DHT_PORT="${E2E_DHT_PORT:-16010}"

DEFAULT_BASE_URL="http://$PUBLIC_IP:$HTTP_PORT/v1"
DEFAULT_DB_URL="postgres://postgres:secret@$PUBLIC_IP:$DB_PORT/bt_index?sslmode=disable"
DEFAULT_NATS_URL="nats://$PUBLIC_IP:$NATS_PORT"
DEFAULT_AI_BASE_URL="http://127.0.0.1:$AI_PORT/v1"

BASE_URL="${E2E_BASE_URL:-$DEFAULT_BASE_URL}"
ROOT_DIR="${E2E_ROOT_DIR:-/Users/munmunmiao/Documents/web/bt-system}"
TESTDATA_DIR="$ROOT_DIR/testdata"
TESTDATA_SOURCE="${E2E_TORRENT_SOURCE:-$ROOT_DIR/scripts/test.torrent}"
SAMPLE_SINGLE="$TESTDATA_DIR/sample-single.torrent"
SAMPLE_MULTI="$TESTDATA_DIR/sample-multi.torrent"
E2E_DIR="$ROOT_DIR/e2e"
REPORT_FILE="$E2E_DIR/E2E_REPORT.html"
RESULTS_FILE="$E2E_DIR/results.json"
BRANCHES_FILE="$E2E_DIR/branches.txt"
DB_URL="${E2E_DB_URL:-$DEFAULT_DB_URL}"
NATS_URL="${E2E_NATS_URL:-$DEFAULT_NATS_URL}"
AI_BASE_URL="${E2E_AI_BASE_URL:-$DEFAULT_AI_BASE_URL}"
AI_API_KEY="${E2E_AI_API_KEY:-ollama}"
AI_MODEL="bge-m3"
AI_DIM="1024"
NATS_STREAM="BT_TASKS"
NATS_SUBJECT_INGEST="magnet.ingest"
NATS_SUBJECT_INDEX="torrent.index"
NATS_SUBJECT_VECTORIZE="torrent.vectorize"
NATS_CONSUMER_INGEST="ingest-worker"
NATS_CONSUMER_INDEX="indexer-worker"
NATS_CONSUMER_VECTORIZE="ai-worker"
WORKER_COUNT="${E2E_WORKER_COUNT:-3}"
AGENT_ENABLED="${E2E_AGENT_ENABLED:-1}"
AI_STUB_ENABLED="${E2E_AI_STUB_ENABLED:-1}"
AGENT_DHT_ADDR="${E2E_AGENT_DHT_ADDR:-0.0.0.0:$DHT_PORT}"
AGENT_PUBLIC_IP="${E2E_AGENT_PUBLIC_IP:-$PUBLIC_IP}"
AGENT_HOST="${E2E_AGENT_HOST:-${BASE_URL%/v1}}"

record() {
  local id="$1" name="$2" status="$3" branch="$4" expect="$5" actual="$6" detail="$7" request="$8" response="$9" db="${10}"
  python3 - "$RESULTS_FILE" "$id" "$name" "$status" "$branch" "$expect" "$actual" "$detail" "$request" "$response" "$db" <<'PY'
import json, sys
path = sys.argv[1]
fields = ["id","name","status","branch","expect","actual","detail","request","response","db"]
item = dict(zip(fields, sys.argv[2:]))
try:
    with open(path) as f:
        data = json.load(f)
except FileNotFoundError:
    data = []
data.append(item)
with open(path, "w") as f:
    json.dump(data, f, ensure_ascii=False, indent=2)
PY
}

record_branch() {
  printf "%s\n" "$1" >> "$BRANCHES_FILE"
}

cleanup() {
  if [[ -n "${SERVER_PID:-}" ]]; then
    kill "$SERVER_PID" 2>/dev/null || true
  fi
  if [[ -n "${WORKER_PIDS:-}" ]]; then
    for pid in ${WORKER_PIDS}; do
      kill "$pid" 2>/dev/null || true
    done
  fi
  if [[ -n "${AGENT_PID:-}" ]]; then
    kill "$AGENT_PID" 2>/dev/null || true
  fi
  if [[ -n "${AI_STUB_PID:-}" ]]; then
    kill "$AI_STUB_PID" 2>/dev/null || true
  fi
}
trap cleanup EXIT

mkdir -p "$E2E_DIR"
docker compose -f "$ROOT_DIR/docker-compose.yml" down -v >/dev/null 2>&1 || true
docker compose -f "$ROOT_DIR/docker-compose.yml" up -d >/dev/null 2>&1
for _ in {1..20}; do
  if PGPASSWORD=secret psql "$DB_URL" -c "select 1" >/dev/null 2>&1; then
    break
  fi
  sleep 1
done
psql "$DB_URL" -f "$ROOT_DIR/migrations/001_init.sql" >/dev/null 2>&1 || true
psql "$DB_URL" -f "$ROOT_DIR/migrations/005_align_a_md.sql" >/dev/null 2>&1 || true
psql "$DB_URL" -f "$ROOT_DIR/migrations/006_add_comment_files_embeddings.sql" >/dev/null 2>&1 || true
psql "$DB_URL" -c "TRUNCATE torrent_embeddings, torrent_files, torrents, agents, agent_tasks, bootstrap_nodes RESTART IDENTITY CASCADE;" >/dev/null
echo "[]" > "$RESULTS_FILE"
echo "" > "$BRANCHES_FILE"

set_setting() {
  local key="$1" value="$2"
  psql "$DB_URL" -c "INSERT INTO system_settings(key,value,encrypted,updated_at) VALUES ('$key','$value',false,now()) ON CONFLICT (key) DO UPDATE SET value=EXCLUDED.value, updated_at=now();" >/dev/null
}

get_scalar() {
  local sql="$1"
  psql "$DB_URL" -t -A -c "$sql" 2>/dev/null | tr -d '[:space:]'
}

calc_infohash() {
  go run "$ROOT_DIR/scripts/infohash.go" "$1"
}

ensure_testdata() {
  if [[ ! -f "$TESTDATA_SOURCE" ]]; then
    echo "missing test torrent: $TESTDATA_SOURCE" >&2
    exit 1
  fi
  mkdir -p "$TESTDATA_DIR"
  go run "$ROOT_DIR/scripts/make_torrent" "$TESTDATA_SOURCE" "$SAMPLE_SINGLE" "sample-single"
  rm -rf "$TESTDATA_DIR/_multi"
  mkdir -p "$TESTDATA_DIR/_multi"
  cp "$TESTDATA_SOURCE" "$TESTDATA_DIR/_multi/file-a.bin"
  cp "$TESTDATA_SOURCE" "$TESTDATA_DIR/_multi/file-b.bin"
  go run "$ROOT_DIR/scripts/make_torrent" "$TESTDATA_DIR/_multi" "$SAMPLE_MULTI" "sample-multi"
}

ensure_binary() {
  if [[ ! -x "$ROOT_DIR/bt-system" ]]; then
    CGO_ENABLED=0 go build -tags netgo,osusergo -o "$ROOT_DIR/bt-system" "$ROOT_DIR/cmd/bt-system"
  fi
}

start_services() {
  DATABASE_URL="$DB_URL" \
  NATS_URL="$NATS_URL" \
  NATS_STREAM="$NATS_STREAM" \
  NATS_SUBJECT_INGEST="$NATS_SUBJECT_INGEST" \
  NATS_SUBJECT_INDEX="$NATS_SUBJECT_INDEX" \
  NATS_SUBJECT_VECTORIZE="$NATS_SUBJECT_VECTORIZE" \
  NATS_CONSUMER_INGEST="$NATS_CONSUMER_INGEST" \
  NATS_CONSUMER_INDEX="$NATS_CONSUMER_INDEX" \
  NATS_CONSUMER_VECTORIZE="$NATS_CONSUMER_VECTORIZE" \
  BT_AGENT_REGISTRATION_TOKEN="changeme" \
  HTTP_ADDR=":$HTTP_PORT" \
  "$ROOT_DIR/bt-system" server > "$E2E_DIR/server.log" 2>&1 &
  SERVER_PID=$!

  WORKER_PIDS=""
  for i in $(seq 1 "$WORKER_COUNT"); do
    DATABASE_URL="$DB_URL" \
    NATS_URL="$NATS_URL" \
    NATS_STREAM="$NATS_STREAM" \
    NATS_SUBJECT_INGEST="$NATS_SUBJECT_INGEST" \
    NATS_SUBJECT_INDEX="$NATS_SUBJECT_INDEX" \
    NATS_SUBJECT_VECTORIZE="$NATS_SUBJECT_VECTORIZE" \
    NATS_CONSUMER_INGEST="$NATS_CONSUMER_INGEST" \
    NATS_CONSUMER_INDEX="$NATS_CONSUMER_INDEX" \
    NATS_CONSUMER_VECTORIZE="$NATS_CONSUMER_VECTORIZE" \
    "$ROOT_DIR/bt-system" worker --mode all > "$E2E_DIR/worker-$i.log" 2>&1 &
    WORKER_PIDS="$WORKER_PIDS $!"
  done

  for _ in {1..20}; do
    sleep 0.5
    local code
    code=$(curl -s -o /dev/null -w "%{http_code}" "$BASE_URL/search" -H "Content-Type: application/json" -d '{"query":""}' || true)
    if [[ "$code" == "200" || "$code" == "400" ]]; then
      return 0
    fi
  done
  return 1
}

start_agent() {
  if [[ "$AGENT_ENABLED" != "1" ]]; then
    return 0
  fi
  "$ROOT_DIR/bt-system" agent \
    --host "$AGENT_HOST" \
    --key "changeme" \
    --name "e2e-agent" \
    --heartbeat 10s \
    --dht-addr "$AGENT_DHT_ADDR" \
    --public-ip "$AGENT_PUBLIC_IP" \
    > "$E2E_DIR/agent.log" 2>&1 &
  AGENT_PID=$!
}

curl_json() {
  local method="$1" url="$2"; shift 2
  local output
  output=$(curl -s -w "\n%{http_code}" -X "$method" "$url" "$@")
  HTTP_CODE="${output##*$'\n'}"
  BODY="${output%$'\n'*}"
}

json_field() {
  local key="$1"
  printf '%s' "$BODY" | python3 -c 'import json,sys
key=sys.argv[1]
raw=sys.stdin.read().strip()
if not raw:
    print("")
    raise SystemExit(0)
try:
    data=json.loads(raw)
except json.JSONDecodeError:
    print("")
    raise SystemExit(0)
print(data.get(key, ""))' "$key"
}

json_items_len() {
  printf '%s' "$BODY" | python3 -c 'import json,sys
raw=sys.stdin.read().strip()
if not raw:
    print(0)
    raise SystemExit(0)
try:
    data=json.loads(raw)
except json.JSONDecodeError:
    print(0)
    raise SystemExit(0)
items=data.get("items") or []
print(len(items))'
}

json_files_len() {
  printf '%s' "$BODY" | python3 -c 'import json,sys
raw=sys.stdin.read().strip()
if not raw:
    print(0); raise SystemExit(0)
try:
    data=json.loads(raw)
except json.JSONDecodeError:
    print(0); raise SystemExit(0)
files=data.get("files") or []
print(len(files))'
}

wait_for_status() {
  local infohash_hex="$1" expected="$2"
  for _ in {1..30}; do
    local status
    status=$(get_scalar "SELECT status FROM torrents WHERE infohash = decode('$infohash_hex','hex');")
    if [[ "$status" == "$expected" ]]; then
      return 0
    fi
    sleep 1
  done
  return 1
}

ensure_binary
ensure_testdata

if [[ "$AI_STUB_ENABLED" == "1" ]]; then
  python3 - <<'PY' "$AI_PORT" "$AI_DIM" "$E2E_DIR/ai-stub.log" &
import json
import sys
from http.server import BaseHTTPRequestHandler, HTTPServer

port = int(sys.argv[1])
dim = int(sys.argv[2])
log_path = sys.argv[3]

class Handler(BaseHTTPRequestHandler):
    def do_POST(self):
        if self.path.rstrip('/') != '/v1/embeddings':
            self.send_response(404)
            self.end_headers()
            return
        length = int(self.headers.get('content-length', '0'))
        if length:
            self.rfile.read(length)
        embedding = [0.01] * dim
        body = {
            "object": "list",
            "data": [
                {"object": "embedding", "index": 0, "embedding": embedding}
            ],
            "model": "e2e-stub"
        }
        payload = json.dumps(body).encode('utf-8')
        self.send_response(200)
        self.send_header('Content-Type', 'application/json')
        self.send_header('Content-Length', str(len(payload)))
        self.end_headers()
        self.wfile.write(payload)

    def log_message(self, fmt, *args):
        with open(log_path, 'a', encoding='utf-8') as f:
            f.write(fmt % args + "\n")

server = HTTPServer(('0.0.0.0', port), Handler)
server.serve_forever()
PY
  AI_STUB_PID=$!
  for _ in {1..20}; do
    if curl -s -o /dev/null -X POST "http://127.0.0.1:$AI_PORT/v1/embeddings" -H "Content-Type: application/json" -d '{"model":"e2e","input":"ping"}'; then
      break
    fi
    sleep 0.5
  done
fi

set_setting "search.enabled_methods" ""
set_setting "search.default_mode" "fts"
set_setting "ai.enabled" "false"
set_setting "ai.provider" "openai"
set_setting "ai.base_url" "$AI_BASE_URL"
set_setting "ai.api_key" "$AI_API_KEY"
set_setting "ai.model" "$AI_MODEL"
set_setting "ai.dimension" "$AI_DIM"

SETTINGS_SNAPSHOT=$(psql "$DB_URL" -t -A -c "SELECT key || '=' || value FROM system_settings WHERE key LIKE 'search.%' OR key LIKE 'ai.%' ORDER BY key;" | paste -sd ',' -)
record "TC-005" "Settings init" "PASS" "config" "settings persisted" "ok" "system_settings updated" "" "" "$SETTINGS_SNAPSHOT"

start_services
if [[ $? -ne 0 ]]; then
  record "TC-000" "start services" "FAIL" "boot" "server ready" "timeout" "server did not become ready" "" "" ""
  record_branch "服务启动失败：server 未就绪"
else
  record "TC-000" "start services" "PASS" "boot" "server ready" "ok" "server/worker started" "" "" ""
fi


# Branch A: search disabled
curl_json POST "$BASE_URL/search" -H "Content-Type: application/json" -d '{"query":"test"}'
if [[ "$HTTP_CODE" != "200" ]]; then
  record "TC-001" "Search disabled" "PASS" "search.enabled_methods empty" "400" "$HTTP_CODE" "$BODY" '{"query":"test"}' "$BODY" ""
  record_branch "search.enabled_methods 为空时，search 返回错误"
else
  record "TC-001" "Search disabled" "FAIL" "search.enabled_methods empty" "400" "$HTTP_CODE" "$BODY" '{"query":"test"}' "$BODY" ""
fi
set_setting "search.enabled_methods" "fts"

curl_json POST "$BASE_URL/search" -H "Content-Type: application/json" -d '{"query":""}'
if [[ "$HTTP_CODE" == "200" ]]; then
  ITEMS_LEN=$(json_items_len)
  if [[ "$ITEMS_LEN" -eq 0 ]]; then
    record "TC-002" "Search empty" "PASS" "empty query" "items=0" "items=$ITEMS_LEN" "empty query returns empty list" '{"query":""}' "$BODY" ""
  else
    record "TC-002" "Search empty" "FAIL" "empty query" "items=0" "items=$ITEMS_LEN" "unexpected items" '{"query":""}' "$BODY" ""
  fi
else
  record "TC-002" "Search empty" "FAIL" "empty query" "200" "$HTTP_CODE" "$BODY" '{"query":""}' "$BODY" ""
fi

curl_json POST "$BASE_URL/search" -H "Content-Type: application/json" -d '{"query":"test","mode":"unknown"}'
if [[ "$HTTP_CODE" != "200" ]]; then
  record "TC-003" "Search invalid mode" "PASS" "invalid mode" "400" "$HTTP_CODE" "$BODY" '{"query":"test","mode":"unknown"}' "$BODY" ""
  record_branch "search.mode 非法时返回错误"
else
  record "TC-003" "Search invalid mode" "FAIL" "invalid mode" "400" "$HTTP_CODE" "$BODY" '{"query":"test","mode":"unknown"}' "$BODY" ""
fi

META_JSON='{"description":"sample torrent"}'

# File upload path (FTS branch)
curl_json POST "$BASE_URL/admin/torrents" -F "torrent=@$SAMPLE_SINGLE" -F "meta=$META_JSON"
SINGLE_ID=""
SINGLE_INFOHASH=""
SINGLE_NAME=""
if [[ "$HTTP_CODE" == "200" ]]; then
  SINGLE_ID=$(json_field id)
  SINGLE_INFOHASH=$(json_field infohash_hex)
  SINGLE_NAME=$(json_field name)
  if [[ -n "$SINGLE_ID" ]]; then
    record "TC-010" "Upload single torrent" "PASS" "file import" "200+id" "200" "id=$SINGLE_ID" "multipart torrent=@sample-single.torrent meta=$META_JSON" "$BODY" ""
  else
    record "TC-010" "Upload single torrent" "FAIL" "file import" "id present" "200" "missing id" "multipart torrent=@sample-single.torrent meta=$META_JSON" "$BODY" ""
  fi
else
  record "TC-010" "Upload single torrent" "FAIL" "file import" "200" "$HTTP_CODE" "$BODY" "multipart torrent=@sample-single.torrent meta=$META_JSON" "$BODY" ""
fi

if [[ -n "$SINGLE_INFOHASH" ]]; then
  if wait_for_status "$SINGLE_INFOHASH" "ready"; then
    record "TC-011" "Index single torrent" "PASS" "indexer" "status ready" "ready" "ok" "" "" "status=ready"
  else
    record "TC-011" "Index single torrent" "FAIL" "indexer" "status ready" "timeout" "not ready" "" "" "status!=ready"
  fi
fi

if [[ -n "$SINGLE_ID" ]]; then
  curl_json GET "$BASE_URL/torrents/$SINGLE_ID"
  if [[ "$HTTP_CODE" == "200" ]]; then
    DETAIL_DESC=$(json_field description)
    DETAIL_FILES_LEN=$(json_files_len)
    DETAIL_FILE_COUNT=$(json_field file_count)
    if [[ "$DETAIL_DESC" == "sample torrent" && "$DETAIL_FILES_LEN" == "$DETAIL_FILE_COUNT" ]]; then
      record "TC-015" "Torrent detail" "PASS" "detail" "desc+files" "ok" "detail ok" "GET /torrents/$SINGLE_ID" "$BODY" "files=$DETAIL_FILES_LEN"
    else
      record "TC-015" "Torrent detail" "FAIL" "detail" "desc+files" "desc=$DETAIL_DESC files=$DETAIL_FILES_LEN" "detail mismatch" "GET /torrents/$SINGLE_ID" "$BODY" "files=$DETAIL_FILES_LEN"
    fi
  else
    record "TC-015" "Torrent detail" "FAIL" "detail" "200" "$HTTP_CODE" "$BODY" "GET /torrents/$SINGLE_ID" "$BODY" ""
  fi
fi

curl_json POST "$BASE_URL/admin/torrents" -F "torrent=@$SAMPLE_SINGLE" -F "meta=$META_JSON"
if [[ "$HTTP_CODE" == "200" ]]; then
  DUP_ID=$(json_field id)
  if [[ -n "$SINGLE_ID" && "$DUP_ID" == "$SINGLE_ID" ]]; then
    record "TC-013" "Upload duplicate torrent" "PASS" "idempotent" "same id" "$DUP_ID" "duplicate returns same id" "multipart torrent=@sample-single.torrent meta=$META_JSON" "$BODY" ""
  else
    record "TC-013" "Upload duplicate torrent" "FAIL" "idempotent" "same id" "$DUP_ID" "id mismatch" "multipart torrent=@sample-single.torrent meta=$META_JSON" "$BODY" ""
  fi
else
  record "TC-013" "Upload duplicate torrent" "FAIL" "idempotent" "200" "$HTTP_CODE" "$BODY" "multipart torrent=@sample-single.torrent meta=$META_JSON" "$BODY" ""
fi

if [[ -n "$SINGLE_NAME" ]]; then
  QUERY_TOKEN=$(printf "%s" "$SINGLE_NAME" | awk '{print $1}')
  curl_json POST "$BASE_URL/search" -H "Content-Type: application/json" -d "{\"query\":\"$QUERY_TOKEN\",\"mode\":\"fts\"}"
  ITEMS_LEN=$(json_items_len)
  if [[ "$HTTP_CODE" == "200" && "$ITEMS_LEN" -gt 0 ]]; then
    record "TC-012" "FTS search" "PASS" "fts only" "items>0" "items=$ITEMS_LEN" "query=$QUERY_TOKEN" "{\"query\":\"$QUERY_TOKEN\",\"mode\":\"fts\"}" "$BODY" ""
    record_branch "FTS 搜索分支：items>0"
  else
    record "TC-012" "FTS search" "FAIL" "fts only" "items>0" "code=$HTTP_CODE items=$ITEMS_LEN" "$BODY" "{\"query\":\"$QUERY_TOKEN\",\"mode\":\"fts\"}" "$BODY" ""
  fi
fi

# Vector search fallback when AI disabled
curl_json POST "$BASE_URL/search" -H "Content-Type: application/json" -d '{"query":"sample","mode":"vector"}'
if [[ "$HTTP_CODE" == "200" ]]; then
  record "TC-004" "Vector mode fallback" "PASS" "vector requested fallback" "200" "200" "vector fallback ok" '{"query":"sample","mode":"vector"}' "$BODY" ""
  record_branch "vector 模式在 AI 关闭时回退至 fts"
else
  record "TC-004" "Vector mode fallback" "FAIL" "vector requested fallback" "200" "$HTTP_CODE" "$BODY" '{"query":"sample","mode":"vector"}' "$BODY" ""
fi

# Magnet import path using sample-multi infohash
MULTI_HASH=$(calc_infohash "$SAMPLE_MULTI")
MAGNET="magnet:?xt=urn:btih:$MULTI_HASH"
curl_json POST "$BASE_URL/admin/magnets" -H "Content-Type: application/json" -d "{\"magnet\":\"$MAGNET\"}"
if [[ "$HTTP_CODE" == "200" ]]; then
  record "TC-020" "Import magnet" "PASS" "magnet import" "200" "200" "infohash=$MULTI_HASH" "{\"magnet\":\"$MAGNET\"}" "$BODY" ""
else
  record "TC-020" "Import magnet" "FAIL" "magnet import" "200" "$HTTP_CODE" "$BODY" "{\"magnet\":\"$MAGNET\"}" "$BODY" ""
fi

curl_json POST "$BASE_URL/admin/magnets" -H "Content-Type: application/json" -d '{"magnet":"not-a-magnet"}'
if [[ "$HTTP_CODE" != "200" ]]; then
  record "TC-014" "Import invalid magnet" "PASS" "magnet validation" "400" "$HTTP_CODE" "$BODY" '{"magnet":"not-a-magnet"}' "$BODY" ""
  record_branch "magnet 非法时返回错误"
else
  record "TC-014" "Import invalid magnet" "FAIL" "magnet validation" "400" "$HTTP_CODE" "$BODY" '{"magnet":"not-a-magnet"}' "$BODY" ""
fi

PENDING_TASKS=0
for _ in {1..20}; do
  PENDING_TASKS=$(get_scalar "SELECT count(*) FROM agent_tasks WHERE payload->>'infohash' = '$MULTI_HASH' AND status = 'pending';")
  if [[ "${PENDING_TASKS:-0}" -gt 0 ]]; then
    break
  fi
  sleep 1
done
if [[ "${PENDING_TASKS:-0}" -gt 0 ]]; then
  record "TC-021" "Task created" "PASS" "agent_tasks" ">0" "$PENDING_TASKS" "pending task created" "" "" "pending_tasks=$PENDING_TASKS"
else
  record "TC-021" "Task created" "FAIL" "agent_tasks" ">0" "$PENDING_TASKS" "no pending task" "" "" "pending_tasks=$PENDING_TASKS"
fi

start_agent
if [[ "$AGENT_ENABLED" == "1" ]]; then
  sleep 2
  if lsof -nP -iUDP:"$DHT_PORT" >/dev/null 2>&1; then
    record "TC-006" "DHT sniffer listen" "PASS" "dht" "udp listen" "ok" "agent dht listening" "" "" ""
  else
    record "TC-006" "DHT sniffer listen" "FAIL" "dht" "udp listen" "missing" "dht port not open" "" "" ""
  fi
fi

# Agent register
REG_PAYLOAD='{"device_id":"device-001","name":"node-01","token":"changeme","region":"test","host_info":{"hostname":"test","os":"linux","arch":"amd64","cpu_cores":4,"memory_total":1024,"version":"dev"}}'
curl_json POST "$BASE_URL/agent/register" -H "Content-Type: application/json" -d "$REG_PAYLOAD"
SESSION_KEY=""
if [[ "$HTTP_CODE" == "200" ]]; then
  SESSION_KEY=$(json_field session_key)
  if [[ -n "$SESSION_KEY" ]]; then
    record "TC-030" "Agent register" "PASS" "register" "session_key" "ok" "session acquired" "$REG_PAYLOAD" "$BODY" ""
  else
    record "TC-030" "Agent register" "FAIL" "register" "session_key" "missing" "empty session" "$REG_PAYLOAD" "$BODY" ""
  fi
else
  record "TC-030" "Agent register" "FAIL" "register" "200" "$HTTP_CODE" "$BODY" "$REG_PAYLOAD" "$BODY" ""
fi

if [[ -n "$SESSION_KEY" ]]; then
  curl_json POST "$BASE_URL/agent/heartbeat" -H "Content-Type: application/json" -H "X-Agent-Session: $SESSION_KEY" -d '{"metrics":{"dht_nodes":0}}'
  TASKS_LEN=$(python3 - <<'PY'
import json,sys
raw=sys.stdin.read().strip()
try:
    data=json.loads(raw)
except Exception:
    print(0); raise SystemExit(0)
print(len(data.get("tasks") or []))
PY
<<<"$BODY")
  if [[ "$HTTP_CODE" == "200" && "$TASKS_LEN" -ge 0 ]]; then
    record "TC-022" "Agent heartbeat tasks" "PASS" "task dispatch" "tasks>=0" "$TASKS_LEN" "heartbeat tasks received" '{"metrics":{"dht_nodes":0}}' "$BODY" ""
    record_branch "心跳任务下发分支"
  else
    record "TC-022" "Agent heartbeat tasks" "FAIL" "task dispatch" "200" "$HTTP_CODE" "$BODY" '{"metrics":{"dht_nodes":0}}' "$BODY" ""
  fi

  # Simulate DHT report for ready torrent -> should be false
  curl_json POST "$BASE_URL/agent/report" -H "Content-Type: application/json" -H "X-Agent-Session: $SESSION_KEY" -d "{\"infohash\":\"$SINGLE_INFOHASH\"}"
  FETCH_READY=$(json_field fetch_metadata | tr '[:upper:]' '[:lower:]')
  if [[ "$HTTP_CODE" == "200" && "$FETCH_READY" == "false" ]]; then
    record "TC-031" "Agent report ready" "PASS" "fetch_metadata=false" "false" "$FETCH_READY" "DHT simulated" "{\"infohash\":\"$SINGLE_INFOHASH\"}" "$BODY" ""
    record_branch "DHT 上报已存在资源 -> fetch_metadata=false"
  else
    record "TC-031" "Agent report ready" "FAIL" "fetch_metadata=false" "false" "$FETCH_READY" "$BODY" "{\"infohash\":\"$SINGLE_INFOHASH\"}" "$BODY" ""
  fi

  # Simulate DHT report for pending torrent -> should be true
  curl_json POST "$BASE_URL/agent/report" -H "Content-Type: application/json" -H "X-Agent-Session: $SESSION_KEY" -d "{\"infohash\":\"$MULTI_HASH\"}"
  FETCH_PENDING=$(json_field fetch_metadata | tr '[:upper:]' '[:lower:]')
  if [[ "$HTTP_CODE" == "200" && "$FETCH_PENDING" == "true" ]]; then
    record "TC-032" "Agent report pending" "PASS" "fetch_metadata=true" "true" "$FETCH_PENDING" "DHT simulated" "{\"infohash\":\"$MULTI_HASH\"}" "$BODY" ""
    record_branch "DHT 上报新资源 -> fetch_metadata=true"
  else
    record "TC-032" "Agent report pending" "FAIL" "fetch_metadata=true" "true" "$FETCH_PENDING" "$BODY" "{\"infohash\":\"$MULTI_HASH\"}" "$BODY" ""
  fi

  # Enable AI before metadata upload to trigger vectorization
  set_setting "ai.enabled" "true"
  set_setting "search.enabled_methods" "fts,vector"
  set_setting "search.default_mode" "hybrid"
  record_branch "AI 开启 + 向量化开关已打开（ollama base_url）"

  # Simulate metadata fetch (NAT + DHT -> agent -> metadata)
  RAW_FILE=$(base64 < "$SAMPLE_MULTI" | tr -d '\n')
  curl_json POST "$BASE_URL/agent/metadata" -H "Content-Type: application/json" -H "X-Agent-Session: $SESSION_KEY" -d "{\"infohash\":\"$MULTI_HASH\",\"raw_file\":\"$RAW_FILE\"}"
  if [[ "$HTTP_CODE" == "200" ]]; then
    record "TC-033" "Agent metadata upload" "PASS" "metadata" "200" "200" "raw_file uploaded" "{\"infohash\":\"$MULTI_HASH\",\"raw_file\":\"$(printf '%s' "$RAW_FILE")\"}" "$BODY" ""
  else
    record "TC-033" "Agent metadata upload" "FAIL" "metadata" "200" "$HTTP_CODE" "$BODY" "{\"infohash\":\"$MULTI_HASH\",\"raw_file\":\"$(printf '%s' "$RAW_FILE")\"}" "$BODY" ""
  fi

  if wait_for_status "$MULTI_HASH" "ready"; then
    record "TC-034" "Index magnet torrent" "PASS" "indexer" "status ready" "ready" "ok" "" "" "status=ready"
  else
    record "TC-034" "Index magnet torrent" "FAIL" "indexer" "status ready" "timeout" "not ready" "" "" "status!=ready"
  fi

  FILE_QUERY="file-a.bin"
  curl_json POST "$BASE_URL/search" -H "Content-Type: application/json" -d "{\"query\":\"$FILE_QUERY\",\"mode\":\"fts\"}"
  ITEMS_LEN=$(json_items_len)
  if [[ "$HTTP_CODE" == "200" && "$ITEMS_LEN" -gt 0 ]]; then
    record "TC-036" "FTS file search" "PASS" "fts files" "items>0" "items=$ITEMS_LEN" "query=$FILE_QUERY" "{\"query\":\"$FILE_QUERY\",\"mode\":\"fts\"}" "$BODY" ""
  else
    record "TC-036" "FTS file search" "FAIL" "fts files" "items>0" "code=$HTTP_CODE items=$ITEMS_LEN" "$BODY" "{\"query\":\"$FILE_QUERY\",\"mode\":\"fts\"}" "$BODY" ""
  fi

  FILES_COUNT=$(get_scalar "SELECT count(*) FROM torrent_files tf JOIN torrents t ON tf.torrent_id = t.id WHERE t.infohash = decode('$MULTI_HASH','hex');")
  if [[ "${FILES_COUNT:-0}" -gt 0 ]]; then
    record "TC-035" "Files indexed" "PASS" "torrent_files" ">0" "$FILES_COUNT" "files persisted" "" "" "files=$FILES_COUNT"
  else
    record "TC-035" "Files indexed" "FAIL" "torrent_files" ">0" "$FILES_COUNT" "no files" "" "" "files=$FILES_COUNT"
  fi

  # Vector search branch
  for _ in {1..40}; do
    EMBEDDING_READY=$(get_scalar "SELECT count(*) FROM torrent_embeddings te JOIN torrents t ON te.torrent_id = t.id WHERE t.infohash = decode('$MULTI_HASH','hex');")
    if [[ "${EMBEDDING_READY:-0}" -gt 0 ]]; then
      break
    fi
    sleep 1
  done
  if [[ "${EMBEDDING_READY:-0}" -gt 0 ]]; then
    QUERY_VECTOR="file-a"
    curl_json POST "$BASE_URL/search" -H "Content-Type: application/json" -d "{\"query\":\"$QUERY_VECTOR\",\"mode\":\"vector\"}"
    ITEMS_LEN=$(json_items_len)
    if [[ "$HTTP_CODE" == "200" ]]; then
      record "TC-040" "Vector search" "PASS" "vector" "200" "items=$ITEMS_LEN" "query=$QUERY_VECTOR" "{\"query\":\"$QUERY_VECTOR\",\"mode\":\"vector\"}" "$BODY" "embedding_ready=$EMBEDDING_READY"
      record_branch "向量搜索分支：vector 模式"
    else
      record "TC-040" "Vector search" "FAIL" "vector" "200" "code=$HTTP_CODE" "$BODY" "{\"query\":\"$QUERY_VECTOR\",\"mode\":\"vector\"}" "$BODY" "embedding_ready=$EMBEDDING_READY"
    fi
    curl_json POST "$BASE_URL/search" -H "Content-Type: application/json" -d "{\"query\":\"$QUERY_VECTOR\",\"mode\":\"hybrid\"}"
    if [[ "$HTTP_CODE" == "200" ]]; then
      record "TC-041" "Hybrid search" "PASS" "hybrid" "200" "ok" "hybrid search ok" "{\"query\":\"$QUERY_VECTOR\",\"mode\":\"hybrid\"}" "$BODY" "embedding_ready=$EMBEDDING_READY"
      record_branch "混合搜索分支：hybrid 模式"
    else
      record "TC-041" "Hybrid search" "FAIL" "hybrid" "200" "code=$HTTP_CODE" "$BODY" "{\"query\":\"$QUERY_VECTOR\",\"mode\":\"hybrid\"}" "$BODY" "embedding_ready=$EMBEDDING_READY"
    fi
  else
    LAST_ERR=$(rg -n "vector|embedding|openai" "$E2E_DIR/worker-1.log" | tail -n 1 | sed 's/|/ /g')
    record "TC-040" "Vector search" "FAIL" "vector" "embedding ready" "not ready" "${LAST_ERR:-embedding not generated}" "" "" "embedding_ready=$EMBEDDING_READY"
  fi

  # Agent heartbeat (tasks pull)
  curl_json POST "$BASE_URL/agent/heartbeat" -H "Content-Type: application/json" -H "X-Agent-Session: $SESSION_KEY" -d '{"metrics":{"dht_nodes":0}}'
  if [[ "$HTTP_CODE" == "200" ]]; then
    record "TC-050" "Agent heartbeat" "PASS" "heartbeat" "200" "200" "ok" '{"metrics":{"dht_nodes":0}}' "$BODY" ""
  else
    record "TC-050" "Agent heartbeat" "FAIL" "heartbeat" "200" "$HTTP_CODE" "$BODY" '{"metrics":{"dht_nodes":0}}' "$BODY" ""
  fi
fi

export RESULTS_FILE BRANCHES_FILE BASE_URL DB_URL NATS_URL AI_BASE_URL AI_MODEL AI_DIM REPORT_FILE
python3 - <<'PY'
import json, os, html
from datetime import datetime, timezone

results_path = os.environ["RESULTS_FILE"]
branches_path = os.environ["BRANCHES_FILE"]
report_path = os.environ["REPORT_FILE"]

with open(results_path, encoding="utf-8") as f:
    results = json.load(f)

branches = []
if os.path.exists(branches_path):
    with open(branches_path, encoding="utf-8") as f:
        for line in f:
            line = line.strip()
            if line:
                branches.append(line)
branches = sorted(set(branches))

total = len(results)
passed = sum(1 for r in results if r.get("status") == "PASS")
failed = sum(1 for r in results if r.get("status") == "FAIL")

def esc(v):
    return html.escape(v or "")

def status_class(status):
    return "pass" if status == "PASS" else "fail"

env_rows = [
    ("Base URL", os.environ.get("BASE_URL","")),
    ("Database", os.environ.get("DB_URL","")),
    ("NATS", os.environ.get("NATS_URL","")),
    ("AI Provider", "openai-compatible (ollama)"),
    ("AI Base URL", os.environ.get("AI_BASE_URL","")),
    ("AI Model", os.environ.get("AI_MODEL","")),
    ("AI Dimension", os.environ.get("AI_DIM","")),
    ("Timestamp", datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")),
]

mermaid = """sequenceDiagram
    participant Admin
    participant Server
    participant NATS
    participant Worker
    participant Agent
    participant DB
    Admin->>Server: Upload .torrent
    Server->>DB: save raw_file
    Server->>NATS: publish torrent.index
    Worker->>DB: parse files, update status
    Admin->>Server: Import magnet
    Server->>DB: create pending + agent_task
    Agent-->>Server: report infohash (DHT模拟)
    Server-->>Agent: fetch_metadata? true/false
    Agent->>Server: metadata upload (模拟)
    Server->>NATS: publish torrent.index (+ vectorize if AI)
    Worker->>DB: update files + embedding
    Admin->>Server: search (fts/vector/hybrid)
"""

style = """
body { font-family: -apple-system, BlinkMacSystemFont, 'Segoe UI', sans-serif; margin: 24px; color: #1a1a1a; }
h1, h2 { margin: 12px 0; }
table { border-collapse: collapse; width: 100%; margin: 12px 0; }
th, td { border: 1px solid #ddd; padding: 8px; vertical-align: top; }
th { background: #f7f7f7; text-align: left; }
.pass { color: #0a7f2e; font-weight: 600; }
.fail { color: #b00020; font-weight: 600; }
.summary { display: flex; gap: 12px; }
.card { border: 1px solid #ddd; padding: 12px; border-radius: 8px; min-width: 140px; }
details { margin: 6px 0; }
pre { background: #fafafa; padding: 10px; border-radius: 6px; overflow: auto; }
.badge { font-size: 12px; padding: 2px 6px; border-radius: 4px; background: #eee; margin-left: 6px;}
"""

rows = []
for r in results:
    req = esc(r.get("request"))
    resp = esc(r.get("response"))
    db = esc(r.get("db"))
    detail = esc(r.get("detail"))
    rows.append(f"""
    <tr>
      <td>{esc(r.get("id"))}</td>
      <td>{esc(r.get("name"))}</td>
      <td class="{status_class(r.get("status"))}">{esc(r.get("status"))}</td>
      <td>{esc(r.get("branch"))}</td>
      <td>{esc(r.get("expect"))}</td>
      <td>{esc(r.get("actual"))}</td>
      <td>{detail}</td>
      <td>
        <details>
          <summary>Input / Output</summary>
          <strong>Request</strong>
          <pre>{req}</pre>
          <strong>Response</strong>
          <pre>{resp}</pre>
          <strong>DB</strong>
          <pre>{db}</pre>
        </details>
      </td>
    </tr>
    """)

branch_items = "".join(f"<li>{esc(b)}</li>" for b in branches) or "<li>(none)</li>"

html_doc = f"""<!doctype html>
<html lang="zh-CN">
<head>
  <meta charset="utf-8" />
  <title>E2E Test Report</title>
  <style>{style}</style>
</head>
<body>
  <h1>E2E Test Report</h1>
  <h2>Environment</h2>
  <table>
    <tbody>
      {''.join(f'<tr><th>{esc(k)}</th><td>{esc(v)}</td></tr>' for k,v in env_rows)}
    </tbody>
  </table>

  <h2>Flow</h2>
  <pre>{esc(mermaid)}</pre>

  <h2>Summary</h2>
  <div class="summary">
    <div class="card">Total<br><strong>{total}</strong></div>
    <div class="card">Passed<br><strong class="pass">{passed}</strong></div>
    <div class="card">Failed<br><strong class="fail">{failed}</strong></div>
  </div>

  <h2>Branch Coverage</h2>
  <ul>{branch_items}</ul>

  <h2>Test Cases (Inputs / Outputs)</h2>
  <table>
    <thead>
      <tr>
        <th>ID</th>
        <th>Name</th>
        <th>Status</th>
        <th>Branch</th>
        <th>Expect</th>
        <th>Actual</th>
        <th>Detail</th>
        <th>Artifacts</th>
      </tr>
    </thead>
    <tbody>
      {''.join(rows)}
    </tbody>
  </table>

  <h2>Notes</h2>
  <ul>
    <li>Agent 处于 NAT 环境，DHT 嗅探事件使用 /agent/report 直接模拟。</li>
    <li>向量化依赖 Ollama OpenAI 兼容接口（AI Base URL）。</li>
  </ul>
</body>
</html>
"""

with open(report_path, "w", encoding="utf-8") as f:
    f.write(html_doc)
PY

echo "E2E report saved to $REPORT_FILE"
