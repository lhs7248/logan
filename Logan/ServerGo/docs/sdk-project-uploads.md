# 普通 SDK 上传自动归属到工作台

统一 Go 服务支持在原有 POST 路径上按上传凭据分流。默认路径为 Web 的 `/logan-web/logan/web/upload.json` 和 Android、iOS 的 `/logan-web/logan/upload.json`。自定义上下文路径时替换 `/logan-web`。独立工作台继续使用 `/logan-web/api/workbench/v1/sdk/web` 与 `/logan-web/api/workbench/v1/sdk/native`。

## 接入

1. 配置 `WORKBENCH_AUTH_FILE` 和工作台存储。为每个应用、环境和项目组合在 `sdkClients` 添加客户端。指定唯一 `id`、已有的 `projectId`、`appId`、`environment` 和允许的 `platforms`（web、android、ios）。每个客户端使用独立随机 `token`，至少 16 个字符，与操作员令牌分开。
2. Web 设置 `WORKBENCH_WEB_PRIVATE_KEY_FILE`，上报体使用配对公钥加密的 v1 记录、`deviceId` 和 `fileDate`。Native 设置 `WORKBENCH_NATIVE_KEY_BASE64` 与 `WORKBENCH_NATIVE_IV_BASE64`，上传原始日志文件，请求头携带 `deviceId`、`fileDate`、`platform`（Android 为 1，iOS 为 2）。日期使用 YYYY-MM-DD。工作台默认上限为 32 MiB，请同时核对代理与 Go 服务的请求大小限制。
3. 可信应用代理验证上报者身份，按服务端配置覆盖写入唯一的 `X-Logan-Upload-Token`，保留原始请求体。代理无法选定凭据时应拒绝请求。不要向浏览器或应用包分发长期凭据。可用 `X-Logan-Upload-ID` 标识同一包的重试，省略时按元数据和内容去重。
4. 用具备项目权限的操作员登录工作台，在“解析与历史”查看文件与解析进度。也可带操作员 Bearer 令牌和 `X-Project-ID` 请求 `GET /logan-web/api/workbench/v1/workspace`，核对 `data.assets` 中的 `origin=sdk`、设备、应用、环境，以及 `sdkUploads` 和 `parseRuns`。无需为每个新任务配置 Mappings。

## 兼容边界

- 不带上传凭据时沿用原日志服务，已有任务的工作台查询仍依赖授权映射。仅提供设备、应用或项目字段无法自动认领任务。
- 带凭据时只写工作台。上传权限和项目来自服务端配置。无效或重复凭据、越权平台、冲突的项目或应用信息、工作台不可用均返回错误，不回退到原日志服务。
- 工作台提交后返回 HTTP 200 和业务码 200。Web 的 `data` 为 true。Native 的 `data` 为上传回执 ID 字符串。此路径不创建旧库任务或 OSS 下载链接，依赖旧下载地址的客户端应保留无凭据模式。接收成功后异步严格解析，失败详情在工作台查看。
