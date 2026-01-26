# 已实施报告（对照 development.md）

更新时间：2026-01-07

## 1. 总览
本报告基于当前代码实现对照 `development.md`。结论分为：**已实现**、**部分实现**、**未实现**、**偏差/差异**。

---

## 2. 架构与模块对照

**Core Binary (`bt-system`)**
- **已实现**：`server` / `worker` / `agent` 三个子命令（`cmd/bt-system`）。

**Web Server (Echo)**
- **已实现**：REST API（`internal/handler`）。

**Ingest/Report Handler**
- **已实现**：上传/磁链/Agent 上报与任务投递（`internal/usecase/ingest.go`, `internal/usecase/agent.go`）。

**Indexer Worker**
- **已实现**：NATS 消费 `torrent.index`，解析 `.torrent`，写入 `torrent_files`，状态更新。

**AI 向量化 Worker**
- **已实现**：消费 `torrent.vectorize`，调用 OpenAI 兼容接口（支持 Ollama base_url）。

**PostgreSQL / Bun ORM**
- **已实现**：Bun ORM + PG schema（`migrations/001_init.sql`, `internal/model`, `internal/repository`）。

**NATS JetStream**
- **已实现**：`magnet.ingest` / `torrent.index` / `torrent.vectorize` 三主题。

---

## 3. 数据库与迁移

**必需扩展**
- **已实现**：`pgcrypto`, `pg_trgm`, `vector`（`migrations/001_init.sql`）。

**核心表结构**
- **已实现**：`torrents`, `torrent_files`, `agents`, `bootstrap_nodes`, `system_settings`, `agent_tasks`。

**HNSW 索引**
- **已实现**：`torrents_embedding_idx`。

**Embedding 维度动态迁移**
- **已实现**：启动/定时检测维度变更，自动重建索引与回填触发（`Repository.EnsureEmbeddingDimension` + `embeddingWatcher`）。

---

## 4. API 与核心流程

### 4.1 文件上传 (File Import)
- **已实现**：`POST /v1/admin/torrents` → 解析、写入 `raw_file`、索引/向量化触发。

### 4.2 磁链导入 (Magnet Import)
- **已实现**：`POST /v1/admin/magnets` → pending + `agent_tasks`。

### 4.3 Agent 注册/心跳/任务
- **已实现**：`/agent/register` / `/agent/heartbeat` / `/agent/task/result`。

### 4.4 DHT 发现与上报
- **已实现**：`/agent/report` + fast-path `fetch_metadata` 回包；Agent LRU 去重（50k / 1h）。

### 4.5 元数据抓取
- **已实现**：Agent 使用 `anacrolix/torrent` 抓取元数据并上传 `/agent/metadata`。

---

## 5. 搜索与向量化

### 5.1 FTS
- **已实现**：`to_tsvector` + `plainto_tsquery` + `pg_trgm`。

**偏差**：
- 文档期望 `websearch_to_tsquery`，实际使用 `plainto_tsquery`（功能较弱）。

### 5.2 Vector
- **已实现**：pgvector + HNSW 索引 + OpenAI SDK 向量生成。

### 5.3 Hybrid
- **已实现**：先 vector 后补 FTS。

---

## 6. 配置体系

- **已实现**：`viper` 支持 YAML + ENV 双读取。
- **策略**：ENV > service section > common section > default。
- **结构**：
```yaml
common: {}
server: {}
worker: {}
```

---

## 7. 测试与验证

**单元测试**
- `internal/torrent/parser_test.go`
- `internal/handler/helpers_test.go`
- `internal/usecase/settings_test.go`

**集成测试**
- `internal/repository/repository_integration_test.go`（pgvector + FTS + vector）

**E2E**
- `scripts/run_e2e.sh` → 输出 `e2e/E2E_REPORT.html`

---

## 8. 已知缺口 / 待实现

### 8.1 文档要求但未实现
- **主动健康检查 (Active Health Check)**：未实现 `get_peers` 主动探测。
- **Audit 日志**：未实现操作审计。
- **AI 开关防抖 (10s cooldown)**：未实现防抖。
- **HTTPS 强制**：未做强制校验（仅文档描述）。
- **`MaxAckPending` 流控**：未显式设置 JetStream consumer 并发限制。

### 8.2 结构差异
- FTS 未使用 `websearch_to_tsquery`（需补）。
- `prompt_builder` 未实现 Tags 拼接（当前无 tags 数据结构）。

---

## 9. 已实现的增强

- Agent 本地 LRU 去重缓存。
- Embedding 维度自动迁移 + 自动回填。
- E2E HTML 可视化报告 + 分支覆盖 + 输入输出记录。

---

## 10. 下一步建议（优先级）

1. **补 Audit**（API 行为审计表或日志）。
2. **实现主动健康检查**（Agent 周期性 get_peers）。
3. **FTS 升级为 websearch_to_tsquery**。
4. **加入 AI 开关防抖机制**（配置变更冷却）。
5. **JetStream MaxAckPending 配置**。
