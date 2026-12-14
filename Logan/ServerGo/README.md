# Logan ServerGo

Hertz + hz + GORM 重写：兼容契约、项目骨架及移动端/Web协议、全部20个旧接口及任务解析链路。

20 个旧业务接口均已登记。默认关闭移动端功能时全部返回 **HTTP 501 / code 501**；配置 `LOGAN_NATIVE_ENABLED=true` 并提供数据库、协议密钥和 OSS 配置后，启用上传、任务下载地址和签名重定向 3 个接口，再配置 `LOGAN_WEB_ENABLED=true`、Web私钥和显式数据库迁移后启用全部10个Web接口；再设置 `LOGAN_NATIVE_QUERY_ENABLED=true` 并校验内部任务表后，接通剩余7个移动端查询/解析接口，全部20个旧映射都有实现。
`/readyz` 始终返回 503，防止被误接入正式流量。`/livez`、`/ping` 返回 200。
Java Server、前端和部署配置保持原样。

隔离镜像构建、容器验收与切换回滚拓扑演练见[容器验收说明](docs/container-validation.md)，实测与环境限制见[进度记录](docs/progress.md)。

Go三类MySQL并发锁修复、Web上传与有效一小时零错误复验见[锁冲突修复报告](docs/go-mysql-lock-recovery.md)。保留租约、fence及幂等校验；只测Go，未操作生产或切流。

活跃请求/任务排空、SIGKILL恢复及真实 Java/Go 数据和 HTTP 往返见[故障与兼容演练](docs/recovery-rehearsal.md)。

默认构建使用 Hertz 官方 `stdjson` 标签，固定使用标准 JSON 编解码，避免本机 Go 1.27 超出 Sonic 当前支持范围后的隐式回退。

## Web 日志正文的 utf8mb4 迁移

Web SDK 解密后的正文可能包含 🌏 等四字节字符。旧表的 `web_detail.content` 使用 utf8mb3 时，上报可成功，但解析后写入详情会失败。部署前先备份数据库，并为已有大表安排 DDL 窗口。迁移只修改正文列，保留 MEDIUMTEXT、非空约束和列注释。已有四字节正文后，回退到 utf8mb3 会有数据丢失风险。

从 Go 项目目录执行以下命令。将 `LOGIN_PATH` 和 `DATABASE_NAME` 替换为目标 MySQL 登录配置名和数据库名。新库先运行前两条创建业务表和 Web 处理表；已经完成这两步的环境直接执行 005。

```sh
mysql --login-path=LOGIN_PATH DATABASE_NAME < ../scripts/migration/mysql/1_init.up.sql
mysql --login-path=LOGIN_PATH DATABASE_NAME < migrations/001_web_processing.sql
mysql --login-path=LOGIN_PATH DATABASE_NAME < migrations/005_web_detail_content_utf8mb4.sql
mysql --login-path=LOGIN_PATH DATABASE_NAME -e "SHOW FULL COLUMNS FROM web_detail LIKE 'content'"
```

最后一条应显示类型 `mediumtext`、排序规则 `utf8mb4_general_ci` 和 `Null: NO`。

2026-12-02 本地验证使用独立 MySQL 8 测试库。从旧版建表脚本开始，实测 005 执行前后正文列字符集由 utf8mb3 变为 utf8mb4。Chrome 使用仓库 Web SDK 的 `logWithEncryption` 和 `report` 发送一条类型 7 日志，实际上报信封为 v1，SDK 返回 `Report succ`。按设备 `sdk-f6e89747ba1c` 查询得到任务 1，第一次请求详情索引即返回日志 1，第一次请求单条详情即得到以下完整正文，与发送前逐字相同。全程只上报一次，未轮询或重试查询。

```text
真实 SDK 加密回查 🌏 + 100% / sdk-f6e89747ba1c
```

## 工作台前后端独立部署

### 统一部署入口：Nginx + Go

部署时推荐由 Nginx 直接托管工作台静态资源，并统一转发 SDK 和工作台 API 到一个 Go 后端容器。使用 `deploy/compose.go.yaml` 和 `deploy/compose.workbench.yaml` 组合，详见[统一部署说明](deploy/README.md#统一工作台部署nginx--go)。前端可以单独构建 Nginx 镜像并独立升级。

### 统一 Go 后端（同一进程）

构建 `go build -tags stdjson -o logan-server .`，按日志服务原有配置启用 MySQL 和 Web/Native 模块。设置 `WORKBENCH_AUTH_FILE` 后，同一监听端口同时承载日志 API 和 `/logan-web/api/workbench/v1/`，工作台使用独立的初始化模块和调查数据存储。前端仍独立构建，`workbench-ui -api` 指向统一服务的地址。未设置授权文件时保留原日志服务启动行为。

工作台 MySQL 新库需依次执行 `sql/workbench/001_state.sql` 、`sql/workbench/002_records.sql` 和 `sql/workbench/003_event_page.sql` 并配置 `WORKBENCH_MYSQL_DSN`、`WORKBENCH_NAMESPACE`。已有命名空间需要[停写转换并核验](docs/workbench-records.md)。分表存储与 `manual-v1` 文件存储模式互斥。工作台就绪检查为 `/workbench-healthz`；原日志服务 `/readyz` 的发布门槛保持不变。

统一入口下，可将 `WORKBENCH_LEGACY_CONFIG_FILE` 的 BaseURL 指向同一服务的回环地址（包含 `/logan-web`），使用有明确项目、任务、设备、来源的 Mappings。Web SDK 原有上传接口保存的日志，登录工作台后从已授权历史任务入口查询和筛选，详情直接来自日志服务；此查询不创建新的工作台日志资产。常规上传路径可通过[项目上传凭据](docs/sdk-project-uploads.md)将新日志直接归属到工作台。未带凭据的任务仍按授权映射读取。

2026-12-03 本地隔离 MySQL 实测：在同一个 Go 进程启用 Web 日志服务和工作台，真实 Web SDK 加密上报返回 Report succ；重启后通过前端代理读取授权任务、索引及包含中文和 emoji 的完整正文，关键词命中 1 条，不存在的关键词命中 0 条，工作台资产数量保持为 0。工作台健康检查返回 200。Go 全量测试、109 项前端测试、14 项工作台 HTTP 业务检查和授权范围回归通过。浏览器实际完成登录、授权任务读取、筛选、详情、人工导入和解析。Native 两条合成加密日志通过本地 OSS 模拟服务验证上传、解析、工作台查询和签名下载内容，未验证云端签名鉴权。Nginx 双容器实测见[部署说明](deploy/README.md)。

在 ServerGo 目录分别构建两个可执行文件。前端包含页面资源和同源代理，后端使用 `api_only` 排除页面资源。默认构建仍支持原来的单进程启动。

```sh
go build -tags stdjson,api_only -o workbench-api ./cmd/workbench
go build -o workbench-ui ./cmd/workbench-ui
```

后端使用工作台专用的授权文件和独立数据目录。以下路径按实际部署替换，授权文件权限设为 0600，数据目录仅供一个实例使用。

```sh
WORKBENCH_AUTH_FILE=/srv/logan/private/auth.json WORKBENCH_DATA_DIR=/srv/logan/data WORKBENCH_PROFILE=manual-v1 WORKBENCH_ADDR=127.0.0.1:8093 ./workbench-api
```

在另一个终端启动前端。打开 http://127.0.0.1:8092/workbench/ ，使用授权文件中的项目 ID 和令牌登录。

```sh
./workbench-ui -addr 127.0.0.1:8092 -api http://127.0.0.1:8093
```

前端只向后端代理 `/logan-web/api/workbench/v1/`，保留请求路径、项目、授权和幂等请求头。后端直接提供 `/healthz` 和 `/readyz`。分机部署时将 `-api` 设为前端服务器可达的工作台 API 源地址（仅协议、主机和端口），内网监听约束见[运维说明](docs/manual-v1-operations.md)。页面更新只需替换前端程序，业务更新只需替换后端程序。

### 本地浏览器验证（2026-12-03）

浏览器从前端 `8092` 登录测试项目 `manual-v1`（Local split），通过同源代理访问 `8093` 上的工作台 API。上传 `browser-1203.jsonl`（425 B）后，页面显示“原文件已保存，等待解析”。在“解析与历史”中新建解析批次，使用严格模式，页面自动显示全部 4 条合成日志。

| 浏览器操作 | 实际结果 |
| --- | --- |
| 搜索 `timeout` 并打开详情 | 命中 1 条，原始事件为第 2 行 `ERROR Network split1203 timeout` |
| 清空关键词，按模块 `Network` 筛选 | 命中 2 条，分别为 `timeout` 和 `success` |
| 保留模块并选择 `INFO` | 仅显示第 4 行 `split1203 success` |
| 继续添加关键词 `timeout` | 匹配 0 条 |
| 点击“清除” | 恢复全部 4 条，顺序为 start、timeout、retry、success |

以上操作全程无需刷新。另有 109 项前端测试、工作台 Go 测试及 14 项 HTTP 检查通过。分别重启前端和后端后，仍能通过前端代理读回同一条已保存的问题记录。

## Web SDK 加密上报到工作台

新版工作台通过 `POST /logan-web/api/workbench/v1/sdk/web` 接收 Web SDK 的 JSON 上报包。工作台保存原始加密包并自动创建严格解析批次。SDK 返回 `Report succ` 表示服务端已接收，解密和解析结果可在“解析与历史”中查看。

1. 在 `WORKBENCH_AUTH_FILE` 的 `sdkClients` 数组中新增上传客户端。填写唯一的 `id`、已有的 `projectId`、`appId`、`environment` 和 `platforms: ["web"]`。为 `token` 生成至少 16 个字符的独立随机值，与操作员及其他上传客户端的令牌分开。项目、应用和环境由服务端配置绑定。
2. 启动工作台 API 前，将 `WORKBENCH_WEB_PRIVATE_KEY_FILE` 指向进程可读的 RSA 私钥文件。在 Web SDK 的 `initConfig` 中配置配对的 `publicKey`。项目能力中的 `webSDKReceiver.configured` 应为 `true`。
3. 将 SDK 的 `reportUrl` 指向应用的同源上报入口。由可信服务端代理校验上报方身份，覆盖写入 `X-Logan-Upload-Token` 后将原始请求体转发到上述工作台路径。独立前端只转发请求，上传凭据由应用代理提供。可用 `X-Logan-Upload-ID` 标识同一包的重试，省略时按元数据和原始包内容去重。
4. 调用 `logWithEncryption`，等待保存成功后调用 `report`，传入设备 ID 和日志日期范围。每条记录都需使用 v1 加密格式，包含明文 v0 的批次会返回 HTTP 422。登录对应项目，在“日志阅读”核对设备、文件和正文。

### 2026-12-03 本地验证

Chrome 运行仓库 Web SDK，经本地代理注入上传凭据，再经过独立前端（8094）转发到工作台 API（8095）。测试项目为 `web-test`，设备为 `sdk-e94ebcfbb6c5`。SDK 一次上报 4 条 v1 加密记录并返回 `Report succ`。工作台自动解析 `2026-12-03.web.json`，浏览器首次进入显示全部 4 条，中文、🌏、加号和百分号均完整保留。

| 浏览器操作 | 实际结果 |
| --- | --- |
| 搜索 `timeout` | 命中第 2、4 条 |
| 搜索 `timeout again` 并打开原始事件 | 仅命中第 4 条，正文为 `真实 SDK 加密回查 🌏 + 100% / sdk-e94ebcfbb6c5 timeout again` |
| 清除筛选 | 恢复全部 4 条 |

Go 回归测试 `TestEncryptedWebSDKUpload` 验证了拒收 v0、重复提交相同加密包只创建一个文件和一个解析批次，以及项目、设备和协议归属。本次使用本地文件存储和测试密钥。样本的级别和模块显示为“未知”，浏览器验证覆盖正文关键词筛选。

## 持久化排查工作台

本地 Go/Web 工作台的固定启动、私有配置及重启保留见 [操作说明](script/workbench-local-README.md)；真实 Android → Go → Web 的验收及边界见 [真机记录](../../docs/product/2026-10-21-logan-workbench/physical-android-acceptance-2026-10-23.md)。

## 启动与验证

本机验证工具链：Go 1.27.0、hz 0.9.7；Hertz 0.10.6、GORM 1.31.2、GORM MySQL driver 1.6.0。

```sh
cd /Users/lhs/Desktop/workspace/APM/logan-env/Logan/Logan/ServerGo
go mod download
go run -tags stdjson .
```

默认监听 `:8080`，业务路由上下文 `/logan-web`，与现有 nginx 转发一致。
如端口被 Java 占用：

```sh
LOGAN_HTTP_ADDRESS=127.0.0.1:18080 go run -tags stdjson .
curl -i http://127.0.0.1:18080/livez
curl -i http://127.0.0.1:18080/readyz
curl -i http://127.0.0.1:18080/logan-web/logan/latest.json
```

开发模式默认不连接数据库。启用连接时，通过环境变量设置 `LOGAN_DB_ENABLED=true` 和 `LOGAN_MYSQL_DSN`，不要将真实 DSN 写入命令历史、文档或 Git。生产模式要求启用数据库。启动连接失败会退出，不执行任何自动迁移。

```sh
make test
make race
make vet
make build
```

`make test` 会检查原 Java 路由和源码指纹，因此源码目录应和 ServerGo 一起保留。完整说明见 [兼容基线](docs/compatibility.md)、[配置](docs/configuration.md)、[阶段进度](docs/progress.md)。

## Java 基线

无需修改 Java 工程，使用独立的 Controller 测试工程：

```sh
mvn -B -f tests/legacy-java/pom.xml test
```

需要 JDK 17 和 Maven 3.9。测试直接编译原 Java 源码，使用 Spring MockMvc/Jackson 执行控制器；service 是隔离替身，不连接 MySQL/OSS。输出在忽略提交的 `tests/contract/captures/java-controller/`。
另有原 Java 协议执行的 12 个合成向量、9 个元数据样本及 9 个含过滤器的 HTTP 样本。Go 测试直接对照这些证据；它们不代替真实 SDK 日志和真实 MySQL/OSS 联调。

有可运行的隔离 Java 部署后，可采集完整 HTTP 证据：

```sh
go run -tags stdjson ./cmd/contract --mode capture \
  --base-url http://127.0.0.1:8080/logan-web \
  --suite safe --out tests/contract/captures/java-http
```

后续 Go 业务完成后，对照同一数据快照验证：

```sh
go run -tags stdjson ./cmd/contract --mode verify \
  --base-url http://127.0.0.1:18080/logan-web \
  --suite safe --reference tests/contract/captures/java-http
```

骨架当前会在验证时失败，这是业务尚未迁移的真实状态。不能把 501 采集为兼容成功基线。

## 脚手架来源

初始工程由官方 `hz new -module logan/servergo` 生成，版本写在 `.hz`。
`router_gen.go`、`biz/router/register.go` 为生成入口；`router.go`、`bootstrap.go` 和 `biz/router/legacy.go` 为手动维护。
本阶段未引入 IDL，不要再次运行 `hz new` 覆盖工程；引入 IDL 后再审查生成更新。

构建脚本输出 `output/bin/logan-server` 与启动脚本。Dockerfile 已提供，隔离 arm64 镜像构建运行已验证，范围见 docs/container-validation.md。

移动端链路与故障边界见 [移动端实现说明](docs/native.md)。OSS 使用阿里云官方 Go SDK V2 1.6.0，真实凭据仅由环境注入。

Web链路、迁移、历史密钥兼容和故障保护差异见 [Web实现说明](docs/web.md)。

移动端查询启用、任务发布、协议兼容边界和验证证据见 [移动端查询说明](docs/native-queries.md)。全部映射迁移完成后readiness仍保持503，等待真实依赖与生产验收。

保留期清理、OSS/临时目录回收、Prometheus 指标和退出流程见 [运维说明](docs/operations.md)。维护需显式执行迁移 002 并开启，默认不执行删除。

单 Go 服务分层保留：候选模板采用原始任务/OSS 30 天、MySQL 解析明细 15 天（`LOGAN_RETENTION=720h`、`LOGAN_DETAIL_RETENTION=360h`）。明细清理不删除原始索引，重新查询同一任务触发既有持久化解析队列；Native 与 Web 原生日志服务适用，工作台独立导入/调查资产不在本清理范围。Web 原始源仍保留在 `web_task.content`，不是 OSS。详见 [保留策略与重解析](docs/operations.md#30-天原始日志--15-天解析明细)。生产维护仍默认关闭。

真实依赖测试与多进程强杀恢复见 [集成验证](docs/integration.md)，压测入口与已测边界见 [容量说明](docs/capacity.md)，最新 [Go并发与一小时实测](docs/capacity-soak.md) 已完成有效时长，但因10次Web上传业务失败及解析重试，稳定性门槛未通过。缺环境明确报告 blocked，不以跳过或仅编译代替通过。

独立 Go 候选与固定镜像发布模板见 [部署说明](deploy/README.md)，告警规则见 [监控说明](deploy/monitoring/README.md)，维护窗口切换与单一写入者回滚见 [发布手册](docs/release-runbook.md)。这些文件不替换原 Java 部署、不自动迁移或切流。

全20接口、真实SDK产物及OSS验收结果见 [端到端验收](docs/e2e-acceptance.md)。

移动端日志丢失修复、历史数据边界与Java差异见 [SDK恢复说明](docs/native-sdk-recovery.md)。

后续实际重建镜像、Go20接口及历史对象容器复验结果见 [容器SDK验收](docs/container-sdk-validation.md)。

已完成但不完整Native任务的默认dry-run、追加补数与受控回滚见 [补数工具](docs/native-reparse.md)。独立入口为 `go build -tags stdjson ./cmd/logan-reparse`，当前只接受隔离库。

补数/回滚提交确认丢失和真实Java/Go读取兼容见 [故障与读取验收](docs/reparse-confirmation.md)。

MySQL强杀重启、连接中断下补数/回滚恢复的矩阵、实测证据与边界见 [数据库故障恢复验收](docs/reparse-database-recovery.md)。

MySQL证书校验、加密连接故障与真实GTID副本提升验证见 [TLS与主从提升验收](docs/reparse-tls-failover.md)。未授权的旧计划/审计跨UUID仍安全拒绝；显式源端见证、预检和单操作授权后的旧操作恢复及回滚见 [受控身份迁移](docs/reparse-identity-migration.md)，不提供自动fencing或无见证追认。

重建镜像后，在身份授权、补数和回滚三个状态检查全20接口与真实SDK的入口和证据边界见 [身份迁移后完整回归](docs/identity-full-regression.md)。

Go全20接口混合并发和分档大日志的工具、实测与失败边界见 [大日志压测验收](docs/all20-large-load.md)：小日志混合及1MiB档正式通过，较大档发现MySQL 1GiB OOM，后续诊断受宿主磁盘限制，整轮稳定性尚未通过。

大日志OOM的字符集/连接保留对照、显式预算及磁盘阻断状态见[MySQL预算定位](docs/large-mysql-budget.md)。磁盘恢复后8/4池三档正式已执行、均未OOM，前两档通过；最大档首轮10次、复核22次brief等待失败，完整性复核通过，稳定性验收仍失败。

阶段 23：32 MiB Native 延迟修复、默认等待预算调整、上传至全部明细核验 P95/P99 及 Go-only 三档正式回归结果见 [大日志延迟报告](docs/native-large-latency.md)。三档本轮通过，历史失败及对照局限仍保留。

实际 iOS 模拟器写入、上传至 Go 并经原 LoganSite 查询和下载的验证结果见 [iOS 整体链路验收](docs/ios-simulator-e2e.md)。

iOS 连续上传及1/8/32MiB实测见 [连续与大日志报告](docs/ios-continuous-large-e2e.md)：连续和1/8MiB通过，32MiB三次因SDK末尾零长度帧头被拒绝，整轮部分通过。

上述32MiB空帧尾已在共享CLogan生成端修复，Go严格校验不变；修复后iOS模拟器三份32MiB及连续/小档回归通过，见 [修复及完整性报告](docs/ios-empty-frame-fix.md)。需要重新编译并更新移动端SDK，历史坏文件仍被拒绝。
