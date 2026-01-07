# bt-system 全流程测试计划（含测试用例）

## 1. 目标与范围

### 1.1 目标
- 验证 bt-system 端到端流程：上传/磁链 -> 入库 -> 队列 -> 索引 -> 搜索
- 验证 Agent 注册/上报/心跳/任务/元数据闭环
- 验证系统配置（system_settings）对搜索与向量化的影响

### 1.2 范围（In Scope）
- API Server（Echo）
- Workers（ingest / index / vectorize）
- PostgreSQL（schema/CRUD/FTS/pgvector）
- NATS JetStream（发布/消费）

### 1.3 不在范围（Out of Scope）
- UI/前端
- 真实 DHT 网络质量与大规模采集
- 权限系统/RBAC/OIDC

---

## 2. 测试环境与依赖

### 2.1 环境
- OS: macOS/Linux
- Go: 1.21+
- PostgreSQL: 16 + pgvector
- NATS: 2.10+ (JetStream enabled)

### 2.2 依赖启动（本地）
```sh
# 启动依赖
docker compose -f bt-system/docker-compose.yml up -d

# 迁移
psql "$DATABASE_URL" -f bt-system/migrations/001_init.sql
psql "$DATABASE_URL" -f bt-system/migrations/005_align_a_md.sql
```

### 2.3 运行服务
```sh
# API
HTTP_ADDR=":8080" \
DATABASE_URL="postgres://postgres:secret@localhost:5432/bt_index?sslmode=disable" \
NATS_URL="nats://127.0.0.1:4222" \
AGENT_REGISTRATION_TOKEN="changeme" \
./bt-system server

# Workers
DATABASE_URL="postgres://postgres:secret@localhost:5432/bt_index?sslmode=disable" \
NATS_URL="nats://127.0.0.1:4222" \
./bt-system worker --mode all
```

---

## 3. 测试数据

### 3.1 必备样本
- `sample-single.torrent`：单文件 torrent
- `sample-multi.torrent`：多文件 torrent

> 说明：请使用你拥有授权内容的 torrent 作为样本。

### 3.2 元数据样本（Upload meta）
```json
{
  "description": "sample torrent"
}
```

---

## 4. 进入/退出准则

### 4.1 进入准则
- DB 和 NATS 可用
- 迁移执行成功
- server/worker 均可启动

### 4.2 退出准则
- 所有 P0/P1 用例通过
- 端到端流程通过（上传/磁链 -> 索引 -> 搜索）

---

## 5. 测试用例

> 约定：API Base = `http://localhost:8080/v1`

### 5.1 基础搜索

| ID | 名称 | 前置条件 | 步骤 | 预期结果 |
|---|---|---|---|---|
| TC-001 | 空搜索 | DB为空 | POST /search | 返回 200，items 为空 |

### 5.2 文件上传与索引

| ID | 名称 | 前置条件 | 步骤 | 预期结果 |
|---|---|---|---|---|
| TC-010 | 上传单文件 torrent | 有 sample-single.torrent | POST /admin/torrents (multipart) | 返回 200，含 id、infohash_hex |
| TC-011 | 上传多文件 torrent | 有 sample-multi.torrent | POST /admin/torrents | 返回 200，file_count > 1 |
| TC-012 | 重复上传幂等 | 已有同 infohash | 再次上传同一 torrent | 返回同一 id 或已存在记录 |
| TC-020 | Worker 索引成功 | Worker 正在运行 | 等待队列处理 | torrents.status=ready，files 写入 |

### 5.3 磁链导入与任务生成

| ID | 名称 | 前置条件 | 步骤 | 预期结果 |
|---|---|---|---|---|
| TC-030 | 磁链导入 | 无 | POST /admin/magnets | 返回 200，status=queued |
| TC-031 | 任务生成 | ingest worker 运行 | 查询 agent_tasks | 生成 fetch_metadata 任务 |

### 5.4 Agent 流程

| ID | 名称 | 前置条件 | 步骤 | 预期结果 |
|---|---|---|---|---|
| TC-040 | Agent 注册成功 | token 正确 | POST /agent/register | 返回 session_key + bootstrap_nodes |
| TC-041 | Agent 心跳获取任务 | 已存在 pending task | POST /agent/heartbeat | 返回 tasks 列表 |
| TC-042 | Agent 上报元数据 | 有合法 raw_file | POST /agent/metadata | 返回 200，触发索引 |
| TC-043 | 任务回执 | 有 task_id | POST /agent/task/result | 状态更新 completed |
| TC-044 | 快速抓取路径 | 有新 infohash | 调用 POST /agent/report 并观察 Agent 日志/服务端日志 | 返回 fetch_metadata=true，Agent 立即尝试 POST /agent/metadata |

### 5.5 搜索模式与向量化

| ID | 名称 | 前置条件 | 步骤 | 预期结果 |
|---|---|---|---|---|
| TC-050 | FTS 搜索 | 有 ready 记录 | POST /search (mode=fts) | 返回匹配项 |
| TC-051 | Vector 搜索 | ai.enabled=true | POST /search (mode=vector) | 返回 similarity 字段 |
| TC-052 | Hybrid 搜索 | ai.enabled=true | POST /search (mode=hybrid) | 返回向量+补充结果 |

### 5.6 任务超时回收

| ID | 名称 | 前置条件 | 步骤 | 预期结果 |
|---|---|---|---|---|
| TC-060 | 任务超时重置 | 有 processing 任务 | 等待 10 分钟 | 任务状态恢复 pending |

---

## 6. 执行流程（全流程）

1. **准备环境**：启动 PG/NATS，执行迁移，启动 server/worker
2. **上传与索引**：执行 TC-010~TC-020
3. **磁链导入与 Agent**：执行 TC-030~TC-043
4. **搜索验证**：执行 TC-050~TC-052
5. **任务回收**：执行 TC-060

---

## 7. 风险与注意事项
- AI/向量化用例依赖 `OPENAI_API_KEY` 和外网可用
- Worker 处理存在异步延迟，测试需留出等待时间
- 测试样本必须为合法授权内容
