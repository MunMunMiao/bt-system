# AGENTS.md

## 项目概览
**bt-system** 是一个 Go 服务，用于 torrent 元数据的采集、索引与 agent 协同。它提供 HTTP API（搜索与管理接口），并包含后台 worker 处理 ingest/index/vectorize 任务，同时支持边缘 agent 上报信息与抓取元数据。

### 主要组件
- **HTTP API Server**：处理搜索、管理类请求与 agent 接口。
- **Worker**：处理 ingest / index / vectorize 任务，依赖 NATS + 数据库。
- **Agent**：在边缘侧注册、上报 infohash、抓取元数据并定期 heartbeat。

## 技术栈
- **语言**：Go
- **HTTP 框架**：Echo
- **数据库**：PostgreSQL（通过 bun）
- **消息队列**：NATS JetStream
- **向量/AI**：可选 OpenAI embedding（`OPENAI_API_KEY`）
- **日志**：`slog`

## 目录结构（关键路径）
- `cmd/`：入口（server/worker/agent）
- `internal/cli/`：CLI 与运行时逻辑
- `internal/config/`：配置加载与优先级规则
- `internal/handler/`：HTTP handler（Echo）
- `internal/usecase/`：业务逻辑
- `internal/repository/`：数据库访问
- `internal/queue/`：NATS/JetStream 集成（stream/subject/consumer 在代码中硬编码）
- `migrations/`：数据库迁移脚本

## 配置规则（层级与优先级）
配置是**分层**的，仅读取 `common` 与当前子命令段落。

**优先级（高 → 低）**：
1. CLI 参数（仅显式传入时生效）
2. 环境变量
3. 子命令段落（`server` / `worker` / `agent`）
4. `common`
5. 内置默认值

### 配置文件示例（YAML）
```yaml
common:
  database_url: "postgres://..."
  nats_url: "nats://..."
  log_level: "warn"

server:
  http_addr: "0.0.0.0:8080"
  agent_registration_token: "..."

agent:
  register:
    host: "https://..."
    key: "..."
  name: "edge-1"
  heartbeat: "10s"

worker:
  log_level: "info"
```

### CLI 用法
`bt-system server|worker|agent --config /path/config.yaml`

## 环境变量（当前）
- **通用**：`HTTP_ADDR`, `DATABASE_URL`, `NATS_URL`, `LOG_LEVEL`, `LOG_FORMAT`, `CONFIG_FILE`
- **Server**：`BT_AGENT_REGISTRATION_TOKEN`
- **Agent**：`BT_AGENT_REGISTER_HOST`, `BT_AGENT_REGISTER_KEY`, `BT_AGENT_NAME`, `BT_AGENT_HEARTBEAT`
- **AI**：`OPENAI_API_KEY`

## 核心行为约束
- **Agent 注册永不开放**：若 server 未配置注册密钥，注册直接拒绝。
- **NATS stream/subject/consumer**：硬编码在代码中，不来自配置。
- **NATS/DB**：缺少配置直接退出；配置存在但连接失败会自动重试。
- **日志**：统一使用 `slog`；默认级别为 `warn`。

## 开发注意事项 / 易踩点
- **没有 `max-upload-bytes` 配置**：上传限制固定 10MB。
- **HTTP 绑定只认 `http_addr`**：不再支持 host + port 拆分。
- **尽量使用 `rg` 搜索**，避免破坏性 git 命令。
- **默认无网络访问权限**，如需联网需显式批准。

## 测试
当前没有固定测试入口，需要时可使用：`go test ./...`

## 修改代码时的约束
- 保持变更小而聚焦，遵循现有结构和风格。
- 修改行为需要同步 README 或文档。
- 配置优先级必须保持：flags > env > service > common > defaults。

