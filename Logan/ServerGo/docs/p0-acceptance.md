# Logan 工作台 P0 验收记录

2026-12-14，在本机隔离环境按[架构路线](../../../docs/architecture.md#7-p0-路线与验收)核对 A–E。基线为 2af46f7。测试数据均为合成内容。以下命令从 Logan/ServerGo 运行。

## A、E 工作台阅读

Chrome 使用 1440 × 960 视口、相同工单、相同批次和同一个 Go API。基线使用 2af46f7 的 app.js，候选使用当前前端。初次读取和五次追加每页 200 条，等待界面更新后，用 Chrome DevTools Protocol 执行垃圾回收，再采样 JS 已用堆。单次同条件结果如下。

| 指标 | 基线 | 候选 |
|---|---:|---:|
| 时间分布请求 | 7 | 1 |
| 第六页 DOM 事件行 | 1,200 | 18 |
| 第六页 JS 堆字节 | 3,534,224 | 2,538,412 |

另一次连读 50 页、10,000 条，四个采样点如下。该流程通过“加载更多”走到第 50 页，未逐行滚动所有正文。堆采样不代表浏览器总内存或峰值。

| 页码 | DOM 事件行 | JS 堆字节 |
|---:|---:|---:|
| 1 | 11 | 1,978,176 |
| 6 | 18 | 2,358,412 |
| 25 | 16 | 2,641,348 |
| 50 | 17 | 2,749,944 |

追加阶段共一次时间分布请求，返回调查后重新校验范围。选择第 1 和第 10,000 行，检查末行复选框焦点。切换到问题调查再返回，日志容器滚动位置前后均为 648803 px。回读已淘汰首页时模拟一次 503，点击重试成功。保存所选证据后，工作台接口返回的两个事件 ID 均与选择一致。正常、空结果、读取失败三个状态与基线截图分别一致，仅遮盖动态同步状态。保留原导航、日志行及工具操作。对照范围仅为本次阅读区变更。

正文页按 200 条读取，保留最近 3 页，滚动回读另缓存至多 3 页。测量值与分页边界按查询保存，最多保留 6 种查询，不把正文、令牌写入浏览历史。正文缓存上限按页计算，实际字节数受日志宽度影响。退出、切换项目或超出历史缓存后，旧游标可能不可用，此时从首屏加载。

复验需 Node 24、Chrome、临时安装的 playwright-core 1.55 和独立的本机工作台。设置 NODE_PATH、CHROME_BIN、WORKBENCH_TEST_URL（仅接受 http 回环端口）、WORKBENCH_ACCEPTANCE_TOKEN、WORKBENCH_TEST_PROJECT 和已创建的私有 WORKBENCH_TEST_OUTPUT。可选 WORKBENCH_READER_BASELINE 指向基线 app.js。运行 `node script/verify-virtual-reader.cjs`。脚本创建合成工单、资产、批次及证据，不用于业务环境。

## B、C、D 数据与权限

在一次性 MySQL 8.0 库执行建表脚本 001–003，设置 LOGAN_TEST_WORKBENCH_MYSQL_DSN 后运行以下测试。

```sh
go test -race -count=1 -run 'TestWorkbenchProjectIsolationMySQL|TestRecordsMySQLRoundTrip|TestParseProcessRecovery|TestParseQueueCapacityAndCancellation' ./internal/workbench
```

- 两个项目上传同名文件。项目不匹配时，原包、批次和事件上下文返回 404。未授权项目及无原包权限读取返回 403。授权事件页面未出现另一个项目的内容、合成 Bearer 凭据或电子邮件。
- 暂停 A 的下载响应写入，在解除暂停前完成 B 的事件读取和调查保存。此处阻塞的是 Go 响应写入器，未模拟公网带宽。
- 冻结快照，分表反向恢复后重新转换。核对完整 State、两个项目各 1,000 条事件顺序、对象引用以及工单重放 ID。原始包一致性另见[恢复演练](workbench-records.md#离线备份和恢复核验)。
- 在解析任务领取后释放测试命名空间的 MySQL 租约。旧实例停止写入，事件仍为 2,000 条。重新打开实例后该任务第二次尝试成功，仅新增 1,000 条。
- 10,000 条阅读样本中，使用第 9,800 条作为游标，EXPLAIN ANALYZE 显示 event_page 索引范围扫描，实际 200 行，循环一次。该结论适用于不附加关键词的游标页。

## SDK 和部署回退

按[SDK 夹具说明](../tests/sdk/README.md)执行实际生产器并设置 LOGAN_SDK_FIXTURE_DIR，运行 `go test -count=1 -v ./tests/sdk`。Android 与 iOS 上传器在主机环境运行。Web SDK 使用 Node、IndexedDB 模拟器与捕获的 XHR 请求体。通过工作台 HTTP 端点验证原包、自动解析、重复提交和预期正文。未连接移动真机或生产云存储。

本地使用 Nginx、Go 和独立 MySQL，原包及密钥使用专用 Docker 卷。基线和候选均在本地已有运行时镜像上覆盖对应版本的 Linux arm64 二进制及前端资源。只读容器使用私有临时卷。首次部署发现未配置 TMPDIR 导致小文件被误报为 413，修复后两版均通过 verify-sdk-workbench.py 的 7 项检查。按基线、候选、回退基线、再切候选的顺序重建两项应用服务。回退和再升级均保留 4 个资产、6 个批次、4 份证据。再次通过网关上传真实 Web SDK 夹具，核对原包字节和幂等批次，浏览器分别显示 Native 与 Web 标记。

以上是隔离环境记录。正式环境的目录挂载、真实 OSS、外网 TLS、跨机故障切换和长期容量结论不在本次本地验收范围内。
