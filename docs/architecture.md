# Logan 1.0 架构

**一个 Web 工作台，一个模块化 Go 服务，MySQL 保存结构化数据，对象存储保存工作台原始日志。** 业务服务层和后台 Worker 都运行在 Go 进程内。排障人员从工作台完成日志阅读、补采和调查。

本文记录 1.0 设计与 P0 验收边界。图 1、2、3、4 描述目标，图 5 标出前端改造点，图 6 对照现有部署配置。实际启用能力以 [Go 实现说明](../Logan/ServerGo/README.md) 和 [部署配置](../Logan/ServerGo/deploy/README.md) 为准。

## 1. 系统边界

```mermaid
flowchart LR
    SDK["iOS / Android / Web SDK"] -->|加密上报| Go["Logan Go Server"]
    User["排障人员"] --> UI["Logan Web 工作台"]
    UI -->|同源 API| Go
    Go --> DB[("MySQL")]
    Go --> OSS[("OSS")]
    Go -.-> Push["推送渠道"]
    Go -.-> Source["源码仓库"]
    Go -.-> Model["AI 模型"]
```

虚线表示按项目配置的外部能力。未配置时仍能导入、解析、检索和阅读日志。Grafana、OTel Collector 和 Victoria 系列均不在 1.0 运行依赖中。日志中的 trace_id 可作为可选关联字段。

## 2. Go 进程内的分层

```mermaid
flowchart TB
    subgraph Go["一个 Logan Go Server 进程"]
        H["HTTP Handler · 请求校验与身份识别"]
        W["Worker · 领任务与重试"]
        subgraph S["Service · 业务服务层"]
            I["接收与解析"]
            Q["检索与上下文"]
            A["调查、证据与补采"]
        end
        H --> I
        H --> Q
        H --> A
        W --> I
        W --> A
        I --> R["Repository · 事务与查询"]
        Q --> R
        A --> R
        I --> F["Storage · 原始文件读写"]
    end
    R --> DB[("MySQL")]
    F --> O[("OSS / 文件")]
```

以读取日志为例，Handler 解析身份和参数，Service 校验项目、批次归属和过期状态，Repository 在授权范围内按游标取页，响应返回前按角色脱敏。Worker 从持久化任务恢复执行，复用相同的业务规则。模块间使用 Go 调用，部署时只启动一个后端进程。

带项目凭据的常规上传直接进入工作台资产和解析批次，原包写入工作台对象存储，数据库保存引用。未带凭据的上传沿用日志服务的 MySQL / OSS 路径。详见[项目归属](../Logan/ServerGo/docs/sdk-project-uploads.md)。

当前 [启动入口](../Logan/ServerGo/bootstrap.go) 统一挂载日志和工作台 API。[工作台路由](../Logan/ServerGo/internal/workbench/routes.go) 仍通过只读适配器访问部分授权任务。收敛前端时保留这些数据读取能力及 SDK 协议。

## 3. 数据的归属和生命周期

```mermaid
flowchart LR
    subgraph DB["MySQL · 目标逻辑实体"]
        Asset["日志资产"] --> Run["解析批次"]
        Run --> Job["持久化任务"]
        Run --> Event["已发布事件"]
        Run --> Stats["时间桶与统计"]
        Case["调查记录"] --> Evidence["证据"]
        Evidence -->|引用| Event
        Asset --> Web["Web 原始包"]
    end
    Asset -->|工作台对象键| OSS[("OSS 或本地文件")]
```

| 数据 | 当前实现 | P0 约束 |
| --- | --- | --- |
| 未带工作台凭据的 SDK 原始日志 | Native 使用 OSS，Web 使用 MySQL 的 web_task.content | 保持各自的重解析来源，单独验证过期与引用失效 |
| 工作台状态 | [MySQL 适配器](../Logan/ServerGo/internal/workbench/mysql.go) 按 namespace 分表保存变化的对象，运行时保留业务元数据，已提交事件与原包按需读取，另有独立文件模式 | 事件按批次拆分，调查按对象更新。写入、审计、幂等回执在同一事务提交 |
| 工作台阅读 | [事件查询](../Logan/ServerGo/internal/workbench/logs.go) 在 MySQL 模式走 event_page 索引续页；上下文走行号索引。时间分布在 MySQL 聚合，批次比较按原始行号关联。事件导出按游标分批读取并逐条脱敏，文件模式保留内存索引 | 用项目、批次、发布版本限定范围，按时间、行号、事件 ID 稳定排序，未知时间置后 |

图中方框表示数据职责。具体表名、字段和迁移以经评审的 SQL 为准。工作台独立导入资产按自身过期规则管理。明细清理后能否重建取决于原始文件与解析配置是否仍可用。

## 4. 从上传到可读

```mermaid
sequenceDiagram
    participant C as SDK
    participant G as Go API
    participant O as 原包存储（本地或 OSS）
    participant D as MySQL
    participant W as Go Worker
    participant U as 工作台
    C->>G: 上传带项目凭据的 Native 或 Web 包
    G->>D: 登记待写对象键
    G->>O: 写入原始字节
    G->>D: 同一事务登记引用、回执与任务并撤销待写记录
    G-->>C: 确认接收
    W->>O: 按授权资产的对象键读取原始文件
    W->>W: 解密、解析、校验
    W->>D: 在事务中分批写入事件
    alt 发布条件满足
        W->>D: 原子提交批次、事件与通知
    else 失败或取消
        W->>D: 回滚事件，按故障类型重试或结束
    end
    U->>G: 查询批次状态与事件页
    G->>D: 校验范围并读取已发布版本
    G-->>U: 返回状态、事件与游标
```

SDK 收到成功响应表示原始包已接收。当前部分日志路径由首次查询触发解析，见 [Web 索引实现](../Logan/ServerGo/internal/weblog/service.go)。工作台在现有 parseRuns 上持久化排队和重试状态，两个 Worker 并发解析。重启取得独占锁后恢复未完成的批次，已发布批次保持不变。上传重试按幂等键去重。OSS 成功而数据库提交失败时记录待核对对象，确认无引用后再按清理策略回收。Worker 发布前复核租约、版本、取消和过期状态。

工作台与带凭据的 SDK 在 HTTP 接收时流式暂存原包并计算 SHA-256，下载在服务锁外分块发送。工作台 MySQL 路径已实现原包分块读取、逐条解析、本地临时文件暂存和单事务分批写入。批量插入期间允许并发读取已发布数据，写操作串行。时间分布与页面诊断命中数由 MySQL 查询时计算。详见[工作台存储说明](../Logan/ServerGo/docs/workbench-records.md)。

## 5. 单一前端的模块职责

```mermaid
flowchart TB
    App["工作台 · 项目与会话"] --> Files["日志资产与解析历史"]
    App --> Collect["补采任务"]
    Collect --> Files
    Files --> Reader["日志阅读器"]
    Reader --> Filter["筛选、时间轴与页面诊断"]
    Reader --> Window["游标窗口与虚拟列表 · P0"]
    Reader --> Case["调查与证据"]
    Case -->|恢复阅读位置| Reader
    Files --> API["统一 API 客户端"]
    Collect --> API
    Reader --> API
    Case --> API
```

[工作台入口](../Logan/ServerGo/internal/workbenchui/static/app.js) 通过[请求封装](../Logan/ServerGo/internal/workbenchui/static/api.mjs)读取事件。[虚拟列表](../Logan/ServerGo/internal/workbenchui/static/virtual-events.mjs)按可视区域和实测行高渲染，正文保留最近三页和回读的至多三页。相同条件追加页复用时间分布，筛选变化后刷新统计。选中项保存 ID，返回时用内存中的分页游标和行高恢复位置。切换项目、退出或权限失效时取消在途分页读取并清空相关缓存。页面入口与交互遵循[产品定稿](product/2026-10-21-logan-workbench/product-design.md)。

## 6. 部署拓扑

```mermaid
flowchart LR
    Browser["浏览器"] -->|工作台页面与 API| N
    SDK["客户端 SDK"] -->|上传| N
    subgraph Apps["统一部署 · 两个应用容器"]
        N["Nginx · 托管工作台静态文件"]
        N -->|同源反向代理| G["Go Server · API 与 Worker"]
    end
    G --> M[("MySQL")]
    G --> O[("OSS")]
    G --> V["私有持久化目录"]
```

Nginx 提供 `/workbench/`，代理 `/logan-web/api/workbench/v1/` 和 SDK 路由。开发用 workbench-ui 可单独启动。统一部署需配置授权文件、工作台数据库和命名空间。当前工作台按命名空间持有独占租约，先按单写实例规划。启动及健康检查见[部署说明](../Logan/ServerGo/deploy/README.md)。

## 7. P0 路线与验收

| 顺序 | 改造范围 | 放行证据 |
| --- | --- | --- |
| A | 统一工作台入口，清理独立站点构建引用，建立基准，合并重复统计请求 | 独立启动、SDK 上报、授权读取、手动导入和调查恢复可用。连续追加五页只取一次同条件统计 |
| B | 拆分事件、批次、调查对象、审计与回执，开发迁移及反向导出 | 冻结快照下逐项目核对 ID、正文摘要、引用、页序和幂等回放，反向恢复无未解释差异 |
| C | 增量事务、分批解析和原子发布 | 改一条备注无需复制完整状态。崩溃重试、取消及租约丢失均无重复发布 |
| D | 索引分页、聚合复用、缩小全局锁范围 | 深页执行计划命中范围索引。项目 A 慢下载时项目 B 仍可阅读和保存调查 |
| E | 可变行高虚拟列表、有界正文缓存和定位恢复 | 连读 50 页后检查 DOM 和堆占用，核对跨页选中、焦点、证据与返回位置 |

先记录样本规模、并发、P95、扫描行数和浏览器堆占用，再确定容量门槛。上表是验收要求。每批分别记录功能结果、真实依赖测试和未覆盖项，涉及页面另做设计对照。迁移先在隔离库演练。切换后若已产生新写入，先停写并反向校验新增数据，再恢复切换前的存储格式。生产迁移与发布按[兼容规则](../.harness/rules/compatibility.md)独立授权。

### P0 验收记录

2026-12-14 的[工作台验收记录](../Logan/ServerGo/docs/p0-acceptance.md)包含 A–E 对应的浏览器、真实 SDK 代码、MySQL 租约与跨项目测试，以及部署和回退条件。生产发布独立授权。
