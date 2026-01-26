# Go 语言实现“资源索引/发布系统”实施文档

---

## 1. 术语与边界

### 1.1 关键术语

* **.torrent**：包含 `info` 字典与 trackers 等信息的种子文件（bencode 编码）。
* **infohash**：对 torrent 的 `info` 字典做 SHA1（20 字节），是资源的全局唯一标识。
* **磁力链接（magnet）**：`magnet:?xt=urn:btih:<infohash>`（本质只是一种引用，不包含文件列表元数据）。
* **DHT（BEP-0005）**：用于 peer 发现（找到有哪些节点在做种/下载），不是“文件名数据库”。

---

## 2. 总体架构

### 2.1 组件视图

* **Core Binary (`bt-system`)**
    * **Web Server (Echo)**：提供 RESTful API 与管理接口。
    * **Ingest/Report Handler**：接收上传与 Agent 上报，通过 NATS SDK 投递任务。
    * **Indexer Worker**：监听 NATS，执行解析、索引与**向量化 (Embedding)**。
* **PostgreSQL (The Store)**
    * **Bun ORM**: 采用 SQL-first 的高性能 ORM 进行数据操作。
    * **Search Engine**: 利用内置 FTS + `pg_trgm` 实现全文搜索；**集成 `pgvector` 实现语义搜索**。
    * **Config Store**: 存储 `bootstrap_nodes` 等系统配置。
    * **Blob Store**: 直接使用 `bytea` 类型存储 `.torrent` 实体文件，减少外部依赖。
* **AI Provider (OpenAI)**
    * 使用 **OpenAI SDK** 调用 Embedding API (`text-embedding-3-small`) 生成文本向量。
* **NATS JetStream (The Message Bus)**
    * 使用官方 Go SDK 实现高可靠、持久化的任务分发（Work Queue）。

### 2.2 数据流（Standard）

#### A. 种子文件导入 (File Import)
1. **Admin** 上传 `.torrent` 文件 → `POST /v1/admin/torrents`。
2. **Echo Handler**：
   * 解析种子，提取 InfoHash 与元数据。
   * 写入 `torrents` 表 (包含 `raw_file`)。
   * 若开启 AI，投递向量化任务。

#### B. 磁力链接导入 (Magnet Import)
1. **Admin** 提交磁链 → `POST /v1/admin/magnets`。
2. **Echo Handler**：
   * 解析 Magnet URI，提取 InfoHash。
   * 写入 `torrents` 表 (`raw_file` 为空，`status`=`pending`)。
   * **生成任务**: 向 `agent_tasks` 表插入 `fetch_metadata` 任务。
3. **Agent** (通过心跳) 领取任务 → DHT 网络抓取元数据 → 上报结果。
4. **Server** 接收元数据 → 补全 `raw_file` → 触发索引与 AI 向量化。

### 2.3 架构示意图（ASCII）

```
[ Edge Agents ] --> [ Echo API Server ] --> [ PostgreSQL (Bun ORM) ]
       ^                   |
       |                   v
       +------------ [ NATS JetStream ]
                           |
                    [ Indexer Worker ]
```

### 2.4 分布式采集与注册机制（无状态模式）

系统采用 **"注册中心 + 动态引导 + 按需抓取"** 的混合模式：

1.  **Agent 标识 (Identity)**：
    *   **设备 ID (Device ID)**：Agent 启动时利用硬件指纹（SMBIOS UUID 等）生成稳定的唯一标识，不依赖 IP。
    *   **Name**: 用户自定义的 Agent 友好名称，用于管理后台展示。

2.  **注册握手 (Registration)**：
    *   Agent 启动命令：`app agent --register-host https://api.xxx --register-key xxxx --name my-node`。
    *   Agent 向 Server 发送注册包：
        ```json
        {
          "device_id": "uuid-v5-machine-id",
          "name": "my-node",
          "token": "psk-xxxx",
          "region": "us-west-1",
          "host_info": {
            "hostname": "server-01",
            "os": "linux",
            "arch": "amd64",
            "cpu_cores": 8,
            "memory_total": 16777216,
            "version": "v1.0.0"
          }
        }
        ```
    *   Server 校验 Token 后，从 `bootstrap_nodes` 表返回当前活跃的 DHT 引导节点。

3.  **发现与双阶段上报流程 (Discovery Flow)**：
    *   **本地去重 (Local De-duplication)**: Agent 内存维护 **LRU Cache** (容量约 50k)，记录最近 1 小时上报过的 InfoHash。重复 Hash 直接丢弃，减少 90%+ 无效网络请求。
    *   **第一阶段 (Hash Discovery)**: 经过去重的新 Hash -> 调用 `POST /v1/agent/report`。
    *   **Server 决策**：Server 检查数据库。若 Hash 已存在且有详情，返回 `fetch_metadata: false`；否则返回 `true`。
    *   **第二阶段 (Metadata Fetching)**：若收到指令，Agent 异步通过 **BEP-0009** 协议抓取元数据（文件名、文件列表、总大小）。
    *   **上报详情**：抓取成功后调用 `POST /v1/agent/metadata` 补全资源信息。

### 2.5 数据生命周期管理 (Data Lifecycle)

## 3. 技术选型（Echo + Bun + NATS）

### 3.1 Go 与基础库

> **版本要求**: 所有依赖库、中间件及 Go 语言本身均强制使用 **最新稳定版 (Latest Stable)**，以确保最佳性能与安全性。

* **HTTP**: `labstack/echo/v4` (高性能、灵活中间件支持)。
* **ORM**: `uptrace/bun` (SQL-first, 极速, 支持 PostgreSQL 特有类型)。
* **AI SDK**: `github.com/openai/openai-go` (官方 Go SDK，用于调用 Embedding 模型)。
* **Queue**: `nats-io/nats.go` (官方 SDK，配合 JetStream 模式)。
* **CLI**: `spf13/cobra`。
* **Torrent 解析**: `github.com/anacrolix/torrent`。
    *   **用途**:
        *   **Client**: 用于 Agent 端的元数据抓取 (Metadata Fetching)。
        *   **Parser**: 用于 Server 端解析 `.torrent` 文件结构。
    *   **编译注意**: 该库核心为纯 Go 实现，但部分可选存储后端（如 SQLite）可能触发 CGO。本项目**无需 SQLite 后端**。
    *   **构建指令**: 建议显式禁用 CGO 以确保静态链接与跨平台兼容性：
        ```bash
        CGO_ENABLED=0 go build -tags netgo,osusergo ...
        ```
* **DHT 交互**: `github.com/anacrolix/dht/v2` (支持 Hook 实现被动嗅探)。
* **设备 ID**: `github.com/denisbrodbeck/machineid` (硬件指纹)。

### 3.2 搜索方案 (混合搜索 Hybrid Search)

系统采用 **关键词匹配 (FTS)** 与 **语义匹配 (Vector)** 相结合的混合搜索策略：

*   **全文检索 (Tier 1)**：PostgreSQL FTS + `pg_trgm`。用于精确匹配文件名、哈希值、特定标识符（如 "S01E01"）。
*   **语义检索 (Tier 2)**：PostgreSQL `pgvector` 扩展。
    *   **模型**: OpenAI `text-embedding-3-small` (1536 维)。
    *   **索引**: HNSW (Hierarchical Navigable Small World) 索引，用于百万级数据的高性能近似最近邻搜索 (ANN)。
    *   **场景**: 处理自然语言查询（如“关于太空旅行的电影”），弥补关键词匹配的不足。

---

## 4. 数据库设计（PostgreSQL）

### 4.0 必需扩展 (Required Extensions)

无论应用层功能开关如何配置，数据库初始化时**必须**安装以下扩展，以确保底层数据结构就绪：
*   `pgcrypto`: 用于生成 UUID。
*   `pg_trgm`: 增强全文检索的模糊匹配能力。
*   `vector`: 提供向量存储与相似度计算能力（即使 AI 功能默认关闭，`torrents` 表中也会预创建 `embedding` 字段）。

### 4.1 核心表（建议）

#### torrents（资源主表）

* `id uuid pk`
* `infohash bytea unique not null`
* `name text not null`
* `description text null`
* `total_size bigint not null`
* `file_count int not null`
* `status text not null` —— `pending|ready|removed`
* `raw_file bytea` —— 存储 .torrent 二进制数据
* `embedding vector(1536)` —— OpenAI 文本向量，HNSW 索引
* `created_at / updated_at`

#### bootstrap_nodes（引导节点表）

* `id uuid pk`
* `address text unique` —— `host:port`
* `is_active boolean`

#### system_settings（系统配置表）

* `key text pk` —— 配置键 (e.g., `search.ai.enabled`, `ai.provider`)
* `value text` —— 配置值
* `encrypted boolean` —— 是否加密存储 (如 API Key)
* `updated_at timestamptz`

#### agent_tasks（任务调度表）

* `id uuid pk`
* `agent_id uuid null` —— 当前执行任务的 Agent
* `type text` —— 任务类型 (e.g., `fetch_metadata`)
* `payload jsonb` —— 任务参数 (e.g., `{"infohash": "..."}`)
* `status text` —— `pending|processing|completed|failed`
* `created_at timestamptz`
* `started_at timestamptz` —— 任务开始时间 (用于超时重置)
* `completed_at timestamptz`
* `error_message text`

---

## 7. DHT 网络交互与资源发现

### 7.1 混合模式 (Hybrid Mode)

为了最大化资源发现效率，Agent 同时运行两种模式：

1.  **被动嗅探 (Passive Sniffing)**：
    *   监听 DHT 的 `OnAnnouncePeer` 请求，实时捕获网络中流转的 InfoHash。
    *   这是发现“未知资源”的主要途径。

2.  **主动查询 (Active Health Check)**：
    *   针对库中已有的资源，定期发起 `get_peers`。
    *   用于更新资源的活跃 Peer 数（健康度）。

### 7.2 元数据获取 (Metadata Exchange)

系统支持两种元数据抓取触发机制，以平衡实时性与可靠性：

1.  **即时路径 (Fast Path)**:
    *   **触发**: Agent 上报新 InfoHash (`/report`)。
    *   **机制**: Server 响应中直接携带 `fetch_metadata: true` 指令。
    *   **优势**: 发现即抓取，效率最高，无需等待心跳周期。

2.  **异步兜底 (Async Task)**:
    *   **触发**: 即时抓取失败、超时，或管理员手动发起重试。
    *   **机制**: Server 生成 `agent_tasks` 记录，Agent 通过心跳 (`/heartbeat`) 领取任务。
    *   **协议**: 使用 BEP-0009 扩展，向 Peer 请求 `.torrent` 的 `info` 字典。

*   **限制**：仅下载元数据，严禁下载/上传实际文件内容以保持合规与轻量。

---

## 8. Agent 通讯与任务调度协议

### 8.1 认证与安全 (Security)

系统采用双层认证机制，所有通讯强制基于 **HTTPS** 以防止中间人攻击。

1.  **注册阶段 (Bootstrap)**
    *   **凭证**: `AGENT_REGISTRATION_TOKEN` (PSK)。
    *   **行为**: Agent 首次启动调用 `POST /register`，Server 验证后下发永久 `session_key`。
2.  **会话阶段 (Session)**
    *   **凭证**: `session_key`。
    *   **行为**: Agent 后续请求头携带 `X-Agent-Session: <key>`。Server 验证其有效性。

### 8.2 心跳与指令下发 (C2 via Heartbeat)

由于 Agent 位于 NAT 后，系统采用 **"Agent 主动轮询 (Pull)"** 模式接收指令。

1.  **心跳 (Heartbeat)**: Agent 每 **10秒** 调用 `POST /heartbeat`，上报自身状态：
    ```json
    {
      "metrics": {
        "dht_nodes": 128,       // 当前连接的 DHT 节点数
        "tasks_pending": 0,     // 内部积压的任务数
        "uptime_seconds": 3600, // 运行时长
        "memory_usage": 102400  // 内存占用 (KB)
      }
    }
    ```
2.  **指令下发 (Command Dispatch)**:
    *   Server 检查 `agent_tasks` 表是否有针对该 Agent 或全局的 `pending` 任务。
    *   响应体中包含任务列表：
        ```json
        {
          "status": "ok",
          "tasks": [
            { "id": "task_01", "type": "fetch_metadata", "payload": { "infohash": "..." } }
          ]
        }
        ```
    *   Server 将任务状态更新为 `processing`，并记录 `started_at`。

### 8.3 任务反馈与容错 (Ack & Recovery)

1.  **任务反馈 (Acknowledgement)**:
    *   Agent 执行完任务后，调用 `POST /task/result` 上报结果（成功数据或错误信息）。
    *   Server 更新任务状态为 `completed` 或 `failed`。

2.  **超时重置机制 (Timeout & Retry)**:
    *   **场景**: Agent 在执行任务时崩溃、断网或被强制终止。
    *   **机制**: Server 端运行后台 "Reaper" 进程。
    *   **逻辑**: 扫描 `agent_tasks` 表中状态为 `processing` 且 `started_at` 超过 **10分钟** 的记录。
    *   **动作**: 判定任务超时，将状态重置回 `pending`，清除 `agent_id`。
    *   **结果**: 任务回归队列，等待下一次被任意存活的 Agent 领取并重新执行。

---

## 9. 队列与消息传递 (NATS JetStream)

### 9.1 设计目标 (削峰填谷)
系统全面采用 **事件驱动 (Event-Driven)** 架构，利用 NATS JetStream 对高并发请求（如批量导入、海量上报）进行缓冲，防止数据库过载和 API 速率限制 (Rate Limit) 触发。

### 9.2 核心主题与流转 (Subjects)

1.  **资源摄入 (`magnet.ingest`)**
    *   **生产者**: API Server (Admin Import / Agent Report)。
    *   **消费者**: Ingest Worker。
    *   **逻辑**: 接收 InfoHash -> 查重 -> 写入 DB (Pending) -> 生成 `fetch_metadata` 任务。
    *   **目的**: 快速响应前端请求，后台异步处理入库与去重。

2.  **索引构建 (`torrent.index`)**
    *   **生产者**: Ingest Worker (当元数据被补全时)。
    *   **消费者**: Indexer Worker。
    *   **逻辑**: 解析 `.torrent` -> 更新 `files` 表 -> 更新 FTS 索引 -> **(条件触发)** 发送 `torrent.vectorize`。

3.  **AI 向量化 (`torrent.vectorize`)**
    *   **生产者**: Indexer Worker / Backfill Job。
    *   **消费者**: AI Worker。
    *   **前置检查**: 仅在 `system_settings.ai.enabled == true` 时投递此消息。
    *   **逻辑**: 组装 Prompt -> 调用 OpenAI -> 更新 `embedding`。
    *   **流控**: 通过 Consumer 的 `MaxAckPending` 严格控制并发数，避免触发 OpenAI Rate Limit。

---

## 11. 部署方案

### 11.1 中间件版本要求
*   **PostgreSQL**: Latest Stable (需预装 `pgvector`, `pgcrypto`, `pg_trgm`)。
*   **NATS JetStream**: Latest Stable。
*   **Golang Runtime**: Latest Stable。

### 11.2 配置（环境变量建议）

* `DATABASE_URL`
* `NATS_URL`
* `AGENT_REGISTRATION_TOKEN` (主服务与 Agent 的预共享密钥)
* `OPENAI_API_KEY` (用于生成向量)

### 11.3 Agent 部署模式

Agent 支持两种运行模式，以适应不同的使用场景：

#### A. 直接运行 (Standalone Mode)
适用于调试、容器化 (Docker) 或非 Systemd 环境。Agent 以前台进程方式运行，日志输出至标准输出。

```bash
# 直接启动，前台运行
bt-system agent \
  --host https://api.example.com \
  --key "my-secret-psk" \
  --name "debug-node" \
  --data-dir ./data
```

#### B. 自动化托管 (Linux Systemd Install)
通过 `--install` 参数实现“零配置”托管安装，将 Agent 注册为后台 Systemd 服务。

*   **设计原则**：
    *   **无配置文件 (No Config File)**：所有运行参数通过 CLI Args 或环境变量注入 Systemd Unit。
    *   **幂等性 (Idempotent)**：重复执行 `--install` 即视为更新配置并重启服务。
    *   **安全性**: 敏感参数 (Token) 通过 `Environment` 写入 Unit 文件，防止 `ps` 泄露。
    *   **快速恢复 (Fast Recovery)**: Agent 会定期将 DHT 路由表缓存至系统临时目录 (e.g., `/tmp/bt-agent-dht.cache`)。重启时优先读取此缓存以加速网络收敛。

*   **安装命令示例**:
    ```bash
    # 必须以 root 运行
    sudo bt-system agent --install \
      --host https://api.example.com \
      --key "my-secret-psk" \
      --name "node-01"
    ```

*   **安装逻辑内部流程**:
    1.  **环境检查**: 确认 `systemd` 存在且为 root 权限。
    2.  **用户创建**: 创建系统用户 `bt-agent` (无 Shell, 无 Home)。
    3.  **目录准备**: 创建 `/var/lib/bt-system` (用于存储 Session Key)，权限归属 `bt-agent`。
    4.  **二进制部署**: 复制自身到 `/usr/local/bin/bt-system`。
    5.  **Unit 生成**: 写入 `/etc/systemd/system/bt-agent.service`：
        ```ini
        [Unit]
        Description=BT System Agent
        After=network-online.target
        Wants=network-online.target

        [Service]
        User=bt-agent
        Group=bt-agent
        ExecStart=/usr/local/bin/bt-system agent --host ${HOST} --name ${NAME} --data-dir /var/lib/bt-system
        Environment="BT_AGENT_REGISTER_KEY=xxxx"  # 敏感信息
        Restart=always
        RestartSec=5s

        [Install]
        WantedBy=multi-user.target
        ```
    6.  **服务激活**: 执行 `systemctl daemon-reload && systemctl enable --now bt-agent`。

---

## 12. 向量化与语义搜索流程 (Vector Implementation)

### 12.1 动态配置与开关 (Dynamic Configuration)

系统搜索行为由数据库中的 `system_settings` 表控制，无需重启服务即可热加载。

*   **配置项定义**：
    *   `search.enabled_methods`: 搜索能力开关，值为逗号分隔字符串。可选值：`fts` (全文搜索), `vector` (AI 语义搜索)。
        *   示例: `fts` (仅开启普通搜索)
        *   示例: `fts,vector` (同时开启，支持混合搜索或切换)
        *   示例: `` (全部关闭，搜索接口不可用)
    *   `search.default_mode`: 默认搜索行为。可选值 `fts` | `vector` | `hybrid`。
    *   `ai.enabled`: 全局 AI 能力主开关。若为 `false`，则停止向量生成，`vector` 搜索也强制不可用。

*   **默认状态 (系统初始化后)**：
    *   `search.enabled_methods` = `fts` (默认仅开启全文搜索)
    *   `ai.enabled` = `false` (AI 关闭)

*   **启用 AI 流程**：
    1.  管理员在后台配置 AI 参数：
        *   `ai.provider` = `openai`
        *   `ai.base_url` = `https://api.openai.com/v1` (支持兼容接口，如 Ollama)
        *   `ai.api_key` = `sk-xxxx`
        *   `ai.model` = `text-embedding-3-small`
        *   `ai.dimension` = `1536` (必须与模型匹配，OpenAI=1536, Nomic=768, BGE=1024)
    2.  管理员更新配置：
        *   `ai.enabled` = `true`
        *   `search.enabled_methods` = `fts,vector`
    3.  **模型/维度变更检测 (Auto-Migration)**:
        *   Server 启动或配置变更时，检查 DB 中 `embedding` 列的维度。
        *   若维度不匹配 (e.g., 从 1536 切到 768)：
            1.  **Drop Index**: 删除旧 HNSW 索引。
            2.  **Truncate Column**: `UPDATE torrents SET embedding = NULL` (清空旧向量)。
            3.  **Alter Column**: `ALTER TABLE ... TYPE vector(768)`。
            4.  **Rebuild Index**: 重建索引。
            5.  **Trigger Backfill**: 触发全量重新向量化。

    4.  **触发回填 (Backfill)**：系统检测到 AI 首次开启或模型变更后，自动启动后台任务，扫描 `torrents` 表中 `embedding` 为空的记录，批量投递至 `torrent.vectorize` 队列。

*   **关闭 AI 流程 (`ai.enabled` -> `false`)**:
    1.  **停止生产**: Indexer 停止投递新向量化任务。
    2.  **快速丢弃 (Drain)**: AI Worker 在消费队列消息时，若检测到开关已关闭，**直接 ACK 并丢弃消息**，不调用 AI 接口。

*   **防抖设计 (Debounce)**:
    *   切换开关接口强制增加 **10秒冷却时间 (Cooldown)**，防止用户频繁切换导致的回填/清理逻辑冲突。

### 12.2 数据流转逻辑

从磁力链接到具备语义搜索能力的闭环流程如下：

1.  **元数据获取 (Metadata Acquisition)**
    *   Agent/Server 获取到 `.torrent` 文件的完整元数据（Info Dictionary）。
    *   **注意**: 仅有 InfoHash (磁链) 是无法生成有效向量的，必须等待 Metadata Fetching 完成。

2.  **文本提取与清洗 (Prompt Construction)**
    *   **Indexer Worker** 在解析种子时，提取以下特征构建待嵌入文本 (Prompt)：
        ```
        Text = "Title: " + Clean(Name) + "; Files: " + Join(Top5_Largest_Files) + "; Tags: " + Join(Tags)
        ```
    *   选取最大的几个文件是为了规避“种子名是乱码但文件名正常”的情况。

3.  **向量生成 (Embedding Generation)**
    *   **前提**: 检查 `system_settings` 中 `ai.enabled` == `true`。若关闭，则跳过此步。
    *   **工具**: 使用 `openai-go` SDK。
    *   **API**: 调用 `embeddings` 端点。
    *   **Model**: 读取配置中的模型名称。
    *   **Action**: 将生成的 `[]float32` (1536 dim) 存入 `torrents` 表的 `embedding` 字段。

4.  **语义搜索 (Semantic Query)**
    *   用户输入查询词 (e.g., "二战题材的纪录片")。
    *   **Server 判断**:
        *   若 `search.mode` == `hybrid` 或 `ai`：调用 AI SDK 将查询词转换为向量，执行向量搜索。
        *   若 `search.mode` == `fts_only`：仅执行传统 SQL `tsquery`。
    *   **DB**: 执行余弦相似度查询（仅在 AI 模式下）：
        ```sql
        SELECT *, 1 - (embedding <=> v_query) as similarity
        FROM torrents
        WHERE similarity > 0.7  -- 阈值过滤
        ORDER BY similarity DESC
        LIMIT 20;
        ```

### 12.3 模型推荐 (Model Recommendations)

系统支持任意兼容 OpenAI API 格式的 Embedding 模型，推荐以下配置：

| 场景 | 模型名称 (Model) | 维度 (Dimension) | 说明 |
| :--- | :--- | :--- | :--- |
| **SaaS (默认)** | `text-embedding-3-small` | 1536 | OpenAI 官方，性价比高，无需运维。 |
| **本地 (速度)** | `nomic-embed-text-v1.5` | 768 | 适合 Ollama 运行，速度快，长文本支持好。 |
| **本地 (中文)** | `bge-m3` | 1024 | 智源 (BAAI) 出品，中文及多语言检索效果最佳。 |

---

## 14. 已交付产物与后续演进

本系统已完成核心架构的开发与验证，以下是已交付的产物清单及建议的后续演进方向。

### 14.1 已交付产物 (Artifacts)

1.  **核心源代码 (`bt-gemini/`)**：
    *   **Single Binary CLI**: 集成 `server`, `worker`, `agent` 子命令。
    *   **Echo Web Stack**: 完整的 REST API 实现。
    *   **Bun ORM Layers**: 包含 PostgreSQL FTS 支持的仓库层。
    *   **DHT Agent**: 支持被动嗅探、主动探测及 BEP-0009 元数据抓取的分布式节点。
2.  **API 规范 (`bt-gemini/openapi.yaml`)**：标准 OpenAPI 3.0 文件，定义了全量接口契约。
3.  **测试指南 (`bt-gemini/TESTING.md`)**：详细的单机/集群全链路测试方案。
4.  **部署清单**：
    *   **Local**: `docker-compose.yml` (App + PG + NATS)。
    *   **Cloud Native**: `k8s/` 目录下的全套 Kubernetes YAML 配置文件。

---

## 15. 开发与实施路线图 (Development Roadmap)

建议按照以下阶段顺序进行开发，以确保系统功能稳步迭代且逻辑自洽。

### Phase 1: 基础设施与核心数据层 (Infrastructure & Core Data)
*   **目标**: 跑通数据库、ORM 和基础配置。
*   **任务**:
    1.  **DB Schema**: 编写 SQL Migration，创建 `torrents`, `system_settings`, `agent_tasks` 等表，启用 `pgcrypto`, `vector` 扩展。
    2.  **Models**: 定义 Go Struct (`Torrent`, `SystemSetting`, `AgentTask`) 并绑定 Bun ORM。
    3.  **Repository**: 实现基础的 CRUD 操作（`GetTorrent`, `SaveTorrent`, `GetSetting`）。
    4.  **CLI Skeleton**: 实现 `bt-system server` 和 `bt-system worker` 的空壳命令框架。

### Phase 2: 资源摄入与存储 (Ingest & Storage)
*   **目标**: 实现 .torrent 文件与磁链的上传、解析与存储。
*   **任务**:
    1.  **NATS Stream**: 初始化 NATS JetStream，创建 `magnet.ingest`, `torrent.index` Stream。
    2.  **API (Upload)**: 实现 `POST /v1/admin/torrents` (File) 和 `POST /v1/admin/magnets` (Magnet)。
    3.  **Ingest Worker**: 消费 `magnet.ingest`，处理去重、入库 (Pending) 和生成 Task 逻辑。
    4.  **Blob Storage**: 实现将 `.torrent` 二进制存入 DB `raw_file` 的逻辑。

### Phase 3: Agent 体系与 DHT 网络 (Agent & DHT)
*   **目标**: 实现分布式节点注册、心跳保活与元数据抓取。
*   **任务**:
    1.  **Agent CLI**: 实现 `bt-system agent` 基础启动与 `--install` 系统集成逻辑。
    2.  **Auth**: 实现 `POST /register` (PSK) 和 Session Key 颁发。
    3.  **C2 System**: 实现 `POST /heartbeat`，支持心跳上报 Metrics 和下发 Tasks。
    4.  **DHT Sniffer**: 集成 `anacrolix/dht`，实现 `OnAnnouncePeer` 被动嗅探与 `/report` 上报。
    5.  **Metadata Fetcher**: 实现 BEP-0009 抓取逻辑，并对接 `fetch_metadata` 任务执行。

### Phase 4: 索引与全文搜索 (Indexing & FTS)
*   **目标**: 解析元数据并提供基础搜索能力。
*   **任务**:
    1.  **Indexer Worker**: 消费 `torrent.index`，解析 `raw_file`，写入 `torrent_files` 表。
    2.  **FTS**: 利用 PG `to_tsvector` 实现 `POST /v1/search` (Keyword Mode)。
    3.  **Audit**: 完善操作审计日志记录。

### Phase 5: AI 向量化与语义搜索 (AI & Vector)
*   **目标**: 集成 OpenAI，实现语义搜索。
*   **任务**:
    1.  **AI Worker**: 消费 `torrent.vectorize`，实现 Prompt 构建与 OpenAI SDK 调用。
    2.  **Toggle Logic**: 实现 `system_settings` 的动态开关、防抖与 Worker 的软停止逻辑。
    3.  **Backfill**: 实现“开启 AI 时自动回填历史数据”的后台 Job。
    4.  **Semantic Search**: 改造 `/v1/search`，支持 `vector` 和 `hybrid` 模式。

### Phase 6: 运维与测试 (Ops & QA)
*   **目标**: 系统加固与交付。
*   **任务**:
    1.  **Systemd**: 验证 Linux 下 `agent --install` 的完整流程。
    2.  **Integration Test**: 编写全链路测试（Upload -> Ingest -> Agent Fetch -> Index -> Search）。
    3.  **Documentation**: 完善 API 文档与部署手册。

### Phase 7: 测试策略与自动化 (Testing Strategy)
*   **原则**: 单元测试覆盖核心逻辑，集成测试依赖 Docker 容器（PostgreSQL, NATS）。
*   **工具**: `go test`, `testcontainers-go` (推荐) 或 `docker-compose`。
*   **流程**:
    1.  **Unit Tests**:
        *   针对 `parser`, `cleaner`, `prompt_builder` 等纯函数逻辑。
        *   运行: `go test ./internal/...`
    2.  **Integration Tests (Middleware)**:
        *   使用 Docker 启动临时 PG (带 pgvector) 和 NATS。
        *   测试 Repository 层 (CRUD, Search) 和 Queue 层 (Pub/Sub)。
        *   运行: `go test -tags=integration ./internal/repository/...`
    3.  **E2E Tests (Full Stack)**:
        *   启动完整的 `server`, `worker` 和模拟的 `agent`。
        *   模拟完整流程：Admin Upload -> Queue -> Worker Index -> Search。
        *   验证 API 返回状态码与数据结构。

### 16. 关键组件测试规范 (Key Component Testing)

为确保系统稳定性，必须对以下关键路径编写详细的单元测试或集成测试：

#### 16.1 种子解析 (Torrent Parser)
*   **目标**: `internal/torrent/parser.go`
*   **Case 1 (Single File)**: 解析单文件种，验证 `Name`, `TotalSize`, `InfoHash`, `Files[0].Path`。
*   **Case 2 (Multi File)**: 解析多文件种，验证文件列表结构及嵌套路径。
*   **Case 3 (Magnet)**: 验证磁力链接解析，提取 InfoHash 和 DisplayName。
*   **Case 4 (Corrupt Data)**: 输入乱码或截断数据，验证错误处理。

#### 16.2 搜索逻辑 (Repository Search)
*   **目标**: `internal/repository/torrent.go` (Integration Test)
*   **依赖**: Docker PG (带 pgvector)。
*   **Case 1 (FTS)**: 插入包含特殊字符（如 "S01E01"）的记录，验证 `websearch_to_tsquery` 能否搜到。
*   **Case 2 (Vector)**: 插入向量，使用已知距离的向量查询，验证排序是否正确。
*   **Case 3 (Hybrid)**: 同时指定 `query` 和 `vector`，验证混合过滤逻辑。

#### 16.3 Agent 交互 (Agent Protocol)
*   **目标**: `internal/usecase/agent.go`
*   **Case 1 (Auth)**: 模拟注册流程，验证 Token 校验与 Session Key 生成。
*   **Case 2 (Heartbeat)**: 模拟心跳包，验证 Metrics 解析与 Task 下发逻辑。
*   **Case 3 (De-duplication)**: 单元测试 `Agent` 的 LRU Cache 逻辑，验证重复 Hash 是否被过滤。

#### 16.4 系统配置解析 (Settings Parsing)
*   **目标**: `internal/usecase/settings.go`
*   **Case 1 (Defaults)**: `repo == nil` 时应回落默认配置（fts 开启、ai 关闭、模型与维度默认值）。
*   **Case 2 (Methods)**: `search.enabled_methods` 解析为空时关闭全部方法；包含逗号与空格时应正确拆分。
*   **Case 3 (AI 参数)**: `ai.enabled/ai.provider/ai.base_url/ai.model/ai.dimension` 解析正确，非法维度应忽略。

#### 16.5 API 辅助函数 (Handler Helpers)
*   **目标**: `internal/handler/helpers.go`
*   **Case 1 (readAll)**: 超过限制应返回错误；限制为 0 时应原样读取。
*   **Case 2 (readJSONRaw)**: 空 body 返回 `{}`；非法 JSON 返回错误。
*   **Case 3 (parseInt64)**: 非法输入回落为 0。
