# 统一 Go 静态发布与可选 Docker 控制面改造计划（Living Plan）

> **状态**：规划对齐中（持续根据 Q&A 补充与修订，确认后开始执行）  
> **基准代码库**：`sitehub`（基于原 `html-llm-single-page` 重构）  
> **待融合对象**：原 `display` 静态展示站（改造完成后退役）  
> **契约参考**：`deployment` 插件的 Site/Deployment 模型、JSON CLI 契约与 Skill 规范  
> **架构图产物**：`.archify/architecture-unified-control-plane/unified-architecture-v2.html`

---

## 1. 目标与核心原则

1. **单二进制统一控制面**：以 Go + Gin + SQLite 为底座，将原 `display` 静态展示站与 `html-llm-single-page` 合并为一个服务，**不再保留独立的 `display` 目录和单独的 nginx 容器**。
2. **Docker 能力完全可选（`DOCKER_ENABLED=auto|true|false`）**：
   - **未开启 Docker**：零外部依赖，纯 Go 单进程即可运行静态站点托管、多文件资源包（`assets/`）、Markdown 在线渲染、单页 HTML 编辑、API/CLI 发布及 Webhook。
   - **开启 Docker**：通过 Go Docker SDK（挂载 `/var/run/docker.sock`）解锁容器/Compose 服务部署、启停、重启、实时日志流与状态监控。
3. **内网 Skill 自助发布**：同事在内网通过统一的 **Skill + 结构化 CLI / API** 即可将静态页面、报告或 Docker 服务发布到本机，全程无需 SSH 登录服务器。
4. **结构化契约优先**：同一份核心能力同时暴露带鉴权的 **REST API** 与 **JSON CLI**（`stdout` 输出结构化 JSON，`stderr` 输出进度），方便 Agent、CI 和人工同时调用。

---

## 2. 融合与退役方案（替代原 `display`）

### 2.1 `embed.FS`（控制面与基础设施）
将以下前端资产全部收编进 Go 的 `embed.FS`，内网离线环境下也可直接打开：
- **站点索引浏览器**（原 `display/site/00-index.html`）：改为调用 Go 目录接口，支持子目录导航、编号徽章、递归搜索与亮暗主题切换；顶栏补齐 `/docs`（Skills 与文档中心）、`/00-services.html`（服务面板）入口，并替换旧 `Display`/`nginx` 文案为 `SiteHub`（已按确认移除 `/admin` 在线编辑器）。
- **Markdown 查看器**（原 `display/site/00-md.html`）：内置 `marked`，支持 TOC 目录、代码块复制、`.md` 互链跳转。
- **服务控制面板**（原 `display/site/00-services.html`）：从纯静态导航升级为动态面板——展示已发布站点、部署版本，并在 Docker 开启时显示容器实时状态与启停/重启/日志按钮。
- **Skills 与平台使用中心**（`/docs` + `/downloads/skill.zip`）：
  - 与 `00-index` 统一的亮/暗双主题界面；
  - 实时拉取 `/api/v1/capabilities` 展示服务版本、`docker_enabled` 状态与支持/预留类型；
  - 展示一体化 `sitehub-skill-vX.Y.Z.zip` 包内清单（`SKILL.md`、`cli-contract.md`、三平台 CLI 二进制、`SHA256SUMS`）并提供一键下载；
  - 提供交互式发布命令生成器（输入 `slug` / 目录自动生成可复制的 `sitehub` CLI 与 `curl` 命令）与路径路由规范说明。
- **在线单页编辑器**（原 `html-llm-single-page/templates/admin.html`）：剥离或本地化公网 CDN 依赖（Tailwind / FontAwesome / Monaco），避免纯内网不可用。

### 2.2 宿主机 FS 映射（`data/sites/`）与资源路径处理
- 原 `display/site/domains/*` 的内容**先拷贝（Copy）**至统一数据目录 `DATA_DIR/sites/`（如 `./data/sites/`），保留原 `display` 作为回退基线，验证稳定后再切换并退役旧 `display`。
- Go 后端通过 `os.DirFS` 与安全文件服务直接读写与托管该目录，**不再把多文件站点强行塞进 SQLite**，完整保留：
  - `assets/`（图片、视频、GDS 产物、附件等相对路径资源）
  - `docs/` 与 `.md` 报告
  - `NAMING.md` 编号规范（`NN-<主题>-<类型>.html`，支持发布时自动分配编号或校验）
- 原 nginx `autoindex_format json`（`/_list/`）由 Go 后端接口 `/api/v1/fs/tree` 实时提供，彻底消除修改 `nginx.conf` 后必须手动重启容器的 inode 缓存问题。
- **路径路由下的资源路径保障（关键）**：
  - 服务端监听 `0.0.0.0:<PORT>`，面向 `192.*` / `192.168.1.*` 内网网段以路径路由访问（`http://<内网IP>:<PORT>/s/<slug>/`）。
  - 访问 `/s/<slug>`（缺末尾 `/`）时自动重定向至 `/s/<slug>/`，保证页面内 `./assets/...`、`docs/...` 等相对路径基准正确。
  - `00-index` 与 `00-md` 的目录树与互链重写逻辑同步适配 `/s/...` 与 `/api/v1/fs/...` 前缀，确保从 `display` 迁入的所有页面图片、视频、`.md` 互链零断链；Skill 打包静态站点时亦校验静态资源是否为相对路径（如 `base: './'`）。

---

## 3. 数据模型设计（SQLite）

参考 `deploy.zip` 的双层抽象，将 `pages` 单表升级为以下四张核心表：

### 3.1 `sites`（站点 / 服务定义）
| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `id` | INTEGER PK | 自增主键 |
| `slug` | TEXT UNIQUE | 唯一访问标识（如 `rtl2gds-spi`、`lad-v2`） |
| `title` | TEXT | 展示名称 |
| `type` | TEXT | `static` \| `single_page` \| `docker_app`（仅已有镜像）；预留 `nextjs` \| `vite` \| `vue` 扩展槽位 |
| `description` | TEXT | 描述 |
| `owner` | TEXT | 创建/负责人（关联 Token 或作者名） |
| `access_policy` | TEXT | `public`（内网直访）\| `token`（需鉴权） |
| `active_deployment_id` | INTEGER | 当前生效的发布版本 ID |
| `runtime_config` | TEXT (JSON) | Docker 模式下的端口、Compose 路径、容器名等配置 |
| `created_at` / `updated_at` | DATETIME | 时间戳 |

### 3.2 `deployments`（发布版本与回滚记录）
| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `id` | INTEGER PK | 发布 ID |
| `site_id` | INTEGER FK | 所属站点 |
| `version` | INTEGER | 站点内递增版本号（v1, v2, ...） |
| `status` | TEXT | `pending` \| `building` \| `ready` \| `failed` \| `rolled_back` |
| `source_type` | TEXT | `tarball` \| `html` \| `git` \| `compose` |
| `artifact_path` | TEXT | 制品/快照路径（用于历史回滚） |
| `checksum` | TEXT | SHA256 校验和 |
| `log_path` | TEXT | 构建与发布日志文件路径 |
| `triggered_by` | TEXT | `cli` \| `web` \| `webhook` |
| `created_at` / `finished_at` | DATETIME | 耗时追踪 |

### 3.3 `api_tokens`（鉴权令牌）
| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `id` | INTEGER PK | 令牌 ID |
| `name` | TEXT | 备注名（如 `colleague-zhangsan`、`ci-runner`） |
| `token_hash` | TEXT UNIQUE | SHA256 哈希存储，不存明文 |
| `role` | TEXT | `admin` \| `publisher` \| `viewer` |
| `last_used_at` | DATETIME | 最近使用时间 |
| `expires_at` | DATETIME | 过期时间（可选） |

### 3.4 `webhooks`（入站与出站配置）
| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `id` | INTEGER PK | Webhook ID |
| `site_id` | INTEGER | 关联站点（出站可为空表示全局事件） |
| `direction` | TEXT | `inbound`（Git 触发）\| `outbound`（通知推送） |
| `provider` | TEXT | `gitea` \| `github` \| `ntfy` \| `generic` |
| `secret_or_url` | TEXT | 签名密钥（入站）或目标 URL（出站） |
| `events` | TEXT (JSON) | 监听事件列表（如 `["deploy.ready","docker.die"]`） |
| `enabled` | BOOLEAN | 是否启用 |

---

## 4. 核心接口与结构化 CLI 契约

### 4.1 REST API（`/api/v1`）
- **系统能力探测**：
  - `GET /api/v1/capabilities` → 返回版本、`docker_enabled`、`fs_root`、支持的站点类型，供 Skill/CLI 启动前自适应。
- **站点管理**：
  - `GET /api/v1/sites`、`POST /api/v1/sites`、`GET /api/v1/sites/:slug`、`PATCH /api/v1/sites/:slug`、`DELETE /api/v1/sites/:slug`
- **发布与回滚**：
  - `POST /api/v1/sites/:slug/deployments`（支持 `multipart/form-data` 上传 `.tar.gz`/`.html` 或 JSON 提交）
  - `GET /api/v1/sites/:slug/deployments`、`GET /api/v1/deployments/:id`、`GET /api/v1/deployments/:id/logs`
  - `POST /api/v1/sites/:slug/rollback`（指定 `deployment_id` 或回退到上一版本）
- **FS 浏览与静态托管**：
  - `GET /api/v1/fs/tree`（替代原 nginx `/_list/`）
  - `GET /s/:slug/*filepath`（静态站点与多文件资源托管，含路径穿越拦截、ETag/304、Range）
  - `GET /page/:slug`（兼容原单页 HTML 访问路径）
- **可选 Docker 控制面**（`DOCKER_ENABLED=false` 时统一返回 `501` / `DOCKER_DISABLED`）：
  - `GET /api/v1/docker/containers`
  - `POST /api/v1/docker/containers/:id/{start,stop,restart}`
  - `GET /api/v1/docker/containers/:id/logs`（支持 `tail` 与 SSE 流）
- **Webhook 与标准通知协议**：
  - `POST /api/v1/webhooks/git/:slug`（校验 `X-Gitea-Signature` / `X-Hub-Signature-256`）
  - 出站通知仅定义标准 `Notifier` 接口与标准协议适配（Webhook JSON / ntfy HTTP 规范），**暂不硬编码或强绑定具体 ntfy 实例**，按需通过配置启用。
- **文档与 Skill 分发**：
  - `GET /docs`（内网接入指南与 API/CLI 速查）
  - `GET /downloads/skill.zip`（内含 `SKILL.md`、`references/` 与配置模板的完整 Skill 压缩包）
  - `GET /downloads/cli/:os/:arch`（可选预编译 `sitehub` 客户端下载）

### 4.2 结构化 CLI（同二进制多命令或独立客户端 `sitehub`）
遵循 `stdout` 纯 JSON、`stderr` 进度日志原则，退出码清晰分类（`0` 成功、`2` 参数/契约校验失败、`3` 鉴权失败、`4` 未开启 Docker、`5` 部署/运行时失败）：
- `sitehub check --json`：探测服务端连通性、Token 有效性及 `docker_enabled` 能力。
- `sitehub sites list|get|create --json`
- `sitehub deploy static --site <slug> --dir <dist> --json`
- `sitehub deploy page --site <slug> --file <index.html> --json`
- `sitehub deploy docker --site <slug> --compose <compose.yml> --json`
- `sitehub deployments status|logs|rollback --id <id> --json`
- `sitehub docker ps|restart|logs --json`

---

## 5. 可选 Docker 控制面与安全边界

1. **`RuntimeDriver` 接口抽象**：
   ```go
   type RuntimeDriver interface {
       Enabled() bool
       Deploy(ctx context.Context, site Site, dep Deployment) error
       Rollback(ctx context.Context, site Site, target Deployment) error
       Status(ctx context.Context, site Site) (RuntimeStatus, error)
       Logs(ctx context.Context, site Site, tail int) (io.ReadCloser, error)
   }
   ```
   - `NoopDriver`：未开启 Docker 时注入，仅处理 `static` / `single_page`，对 `docker_app` 返回明确错误码。
   - `DockerDriver`：基于 Go Docker SDK 连接 `DOCKER_HOST`（默认 `unix:///var/run/docker.sock`），封装容器生命周期与 Compose 编排，并后台监听 `Events` 流捕捉 `die`/`oom` 推送出站 Webhook。
2. **安全底线**：
   - 所有写操作、CLI/API 管理接口与 Docker 接口**强制 Bearer Token 鉴权**。
   - 压缩包解压严格校验相对路径（禁止 `..` 穿越、禁止软链接逃逸到 `sites/` 之外）。
   - 若同事上传 `docker_app`，服务端校验允许的端口范围、禁止非授权特权模式（`privileged: true`）或任意宿主机敏感目录挂载（白名单控制）。

---

## 6. 内网同事 Skill 设计

在仓库内新增 `skill/` 目录（可直接打包分发给同事的 Agent）：
- `SKILL.md`：定义「识别项目类型 → 能力预检（`sitehub check`）→ 临时目录脱敏打包（剔除 `.git`/`.env`/`node_modules`）→ 调用发布 CLI/API → 轮询终态并返回内网访问链接」。
- `references/cli-contract.md`：CLI JSON 返回结构与错误码对照表。
- `references/static-and-docker.md`：静态站点打包规范与 Docker 服务端口/健康检查要求。

---

## 7. 分阶段实施路线

- **Phase 1：底座升级与 `display` 融合**
  - 引入鉴权中间件、SQLite 新表结构（`sites` / `deployments` / `api_tokens` / `webhooks`）与兼容迁移。
  - 实现 FS 映射管理（`data/sites/`）、安全静态文件服务、`/api/v1/fs/tree`，把 `00-index`/`00-md`/`00-services` 收编进 `embed.FS` 并本地化前端依赖。
  - 将原 `display` 静态站点的 `domains/` 数据迁入新目录并验证所有现有报告/演示页访问正常后，退役旧 `display` 容器。
- **Phase 2：可选 Docker 控制面与 Webhook**
  - 实现 `RuntimeDriver`（`NoopDriver` + `DockerDriver`）及 `DOCKER_ENABLED` 开关。
  - 在 `00-services` 面板接入容器状态、日志查看与启停控制。
  - 接入 Git 入站 Webhook 与 `ntfy` 出站告警。
- **Phase 3：结构化 CLI 与内网 Skill 交付**
  - 完成 `sitehub` CLI（JSON 契约）与多平台交叉编译脚本。
  - 编写并验证内网发布 `SKILL.md`，在真实静态项目与 Docker 项目上跑通端到端发布与回滚。

---

## 8. 标准代码结构与「Why-First」注释规范

### 8.1 标准 Go 目录结构
采用社区标准的 `cmd/` + `internal/` + `pkg/` 分层，职责清晰、防止循环依赖：

```text
sitehub/
├── cmd/
│   ├── server/main.go          # 服务端入口：组装依赖、注入 RuntimeDriver、启动 HTTP 与 EventBus
│   └── sitehub/main.go         # 结构化 CLI 客户端入口（或合为多子命令单二进制）
├── internal/
│   ├── config/                 # 环境变量与配置加载
│   ├── domain/                 # 核心领域模型（Site, Deployment, Event, Errors）与纯接口定义
│   ├── store/sqlite/           # SQLite 持久化实现与 Schema 迁移
│   ├── storage/fs/             # 宿主机 data/sites/ 映射、目录树扫描、防穿越安全托管
│   ├── runtime/                # RuntimeDriver 接口 + noop（无 Docker）+ docker（Go Docker SDK）
│   ├── deploy/                 # 责任链式部署流水线（Step 编排、状态机、回滚）
│   ├── events/                 # 内存 Pub/Sub EventBus 与标准 Notifier 接口（Webhook/ntfy 协议）
│   ├── observability/          # 无感插桩：slog 结构化日志、Metrics 指标、Decorator 包装器
│   ├── transport/http/         # Gin 路由、中间件链、REST API、静态资源与 skill.zip 分发
│   └── assets/                 # embed.FS 静态资源（00-index/00-md/00-services/docs/skill.zip）
├── skill/                      # 内网同事 Skill 源码（构建时或运行时打包为 skill.zip）
│   ├── SKILL.md
│   └── references/
├── Dockerfile
├── docker-compose.yml
└── PLAN.md
```

### 8.2 源码注释原则（写「为什么」，不记流水账）
- **文件级设计说明（Design Rationale）**：每个 `.go` 源文件顶部必须包含一段简短的设计注释，说明：
  1. **Why**：为什么存在这个抽象/边界（解决什么耦合、防什么并发或安全坑）；
  2. **Invariants**：该模块维护的核心不变量（如路径不能逃逸出 `sitesRoot`、状态机只能单向跃迁等）。
- **拒绝流水账**：不写 `// 初始化变量`、`// 查询数据库` 这类重复代码字面意思的废话注释，只解释**权衡取舍、非显而易见的约束与边界条件**。

---

## 9. 责任链、发布订阅与无感插桩的无缝融合

为了让日志/指标埋点、前置校验、通知推送不污染核心业务逻辑，三者在 Go 中通过**函数式中间件 + 接口装饰器 + 异步事件总线**自然协同：

1. **责任链模式（Chain of Responsibility）——管流程与门禁**
   - **HTTP 接入链**：`RequestID` → `Metrics/AccessLog` → `BearerAuth/HMAC` → `RoleGuard` → `Handler`。业务 Handler 只管从 `context` 取已校验身份，不关心鉴权和统计细节。
   - **部署流水线链（`DeployStep`）**：将发布拆为标准链路：`PreflightStep`（能力/权限）→ `SanitizeStep`（解压/防穿越/NAMING 校验）→ `MaterializeStep`（写 FS 或调用 `RuntimeDriver`）→ `ActivateStep`（切换 `active_deployment_id`）→ `EmitEventStep`。
   - **动态拼装**：`static`、`single_page`、`docker_app` 各自组合所需 Step；任意一步返回错误即自动短路，并触发 `defer` 清理临时目录。

2. **发布订阅模式（Pub/Sub EventBus）——管解耦与异步扩散**
   - 核心引擎和 `DockerDriver` 只负责在状态变化时向轻量级内存 `EventBus` 发布领域事件（如 `deploy.started`、`deploy.ready`、`deploy.failed`、`docker.die`），**完全不知道下游是谁**。
   - 各类订阅者按 Topic 异步消费、互不阻塞主请求：
     - **标准通知订阅者**：实现统一的 `Notifier` 接口（支持标准 Webhook JSON / ntfy HTTP 协议，配置即用，不强绑特定服务端）；
     - **审计订阅者**：持久化关键操作记录；
     - **实时面板订阅者**：向 Web 控制台（`00-services`）的 SSE 连接推送状态更新。

3. **无感插桩（Seamless Instrumentation）——管可观测性**
   - **不侵入业务函数签名**：不把 `logger` 或 `metrics` 指标对象硬塞进每个业务参数。
   - **双层零侵入埋点**：
     - **外层中间件**：HTTP 路由链自动采集 QPS、P99 耗时、错误码，并把 `trace_id` 注入 `context.Context`；
     - **接口装饰器（Decorator）**：用 `InstrumentedDriver` 包装 `RuntimeDriver`、用 `TimedStep` 包装每个 `DeployStep`——在不修改一行部署或 Docker 逻辑的情况下，自动统计每一步耗时、失败率并输出带 `trace_id` 的结构化日志（`slog`）与 `/metrics` 端点。

---

## 10. 待确认问题与决策记录（Q&A Log）

> 后续你提出的问题与我们敲定的设计细节将持续追加到本节。

- [x] **Q0-1（已确认）**：`ntfy` 等通知通道只需实现标准接口/协议适配（`Notifier`），暂不硬编码对接具体实例。
- [x] **Q0-2（已确认）**：必须内置文档（`/docs`）与 Skills `.zip` 包（`/downloads/skill.zip`）一键下载入口，方便内网同事自助领取。
- [x] **Q0-3（已确认）**：采用标准 Go 目录结构（`cmd/` + `internal/`），每个源文件头部写明「为什么这么设计」而非流水账，并无缝融合责任链、Pub/Sub 与装饰器插桩。
- **Q1（已确认 ✅）**：服务端监听 `0.0.0.0:<PORT>`，使用内网 IP（`192.*` / `192.168.1.*` 网段）+ 路径路由（`/s/<slug>/`、`/page/<slug>`），不做泛域名；必须做好 `/s/<slug>` → `/s/<slug>/` 末尾斜杠重定向及相对资源路径、`00-md` 互链适配。
- **Q2（已确认 ✅）**：Skill 完全参考 `deploy.zip` 的**带版本号一体化打包模式**，把 `SKILL.md`、`references/`、平台包装脚本及多平台预编译 `sitehub` CLI + `SHA256SUMS` 一次性打包在 `/downloads/skill.zip`（如 `sitehub-skill-vX.Y.Z.zip`），避免同事端扯皮。
- **Q3（已确认 ✅）**：Docker 模式当前**仅支持已有镜像（Prebuilt Image）** 的部署与编排，暂不做服务端 `docker build`；在 `Site.Type` / `DeployStep` / `RuntimeDriver` 中**预留 Next.js / Vite / Vue / 单页构建部署的扩展槽位**，当前暂不实现。
- **Q4（已确认 ✅）**：原 `display` 静态站点的 `domains/` 内容**先拷贝（Copy）到新服务的 `data/sites/`**，等测试稳定、确认资源路径与功能完全无误后再切换并清理原 `display` 目录。
