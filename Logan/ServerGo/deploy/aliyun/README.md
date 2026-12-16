# 阿里云 ECS 单机工作台联调（RC-01）

在 Linux ECS 的 ServerGo 目录执行。仅管理同一台机器的 logan-aliyun-rc 项目，Nginx 绑定 127.0.0.1 的 8092 端口。外层 HTTPS 和访问控制另行配置。此入口使用工作台的独立 RDS 连接和 OSS 配置，LOGAN_ENV=development，默认关闭兼容业务接口和维护任务。它不创建云资源、不执行 SQL、不切换公网流量。

## 一次性准备

1. 使用 Python 3.9+、本机 rootful Docker 和支持 raw env_file、!reset、up --wait 的 Compose v2.30+。使用 root 的 Docker 凭据登录受信任的镜像仓库。服务器需有足够空间同时保留两版镜像。
2. 在隔离的 RDS MySQL 8 库按[分表说明](../../docs/workbench-records.md)完成 001 至 003 建表，存量库先做转换和回填。确认镜像信任 RDS 的 TLS 证书。准备独立私有 OSS 桶，凭据权限限定到该桶的 workbench/raw/。配置文件不得放在源码或镜像中。
3. 从同一提交构建并推送两份适配 ECS 架构的镜像。后端使用 ServerGo/Dockerfile，前端使用 ServerGo/deploy/gateway/Dockerfile，构建上下文均为 ServerGo。核实仓库返回的 manifest 摘要。不要使用本地镜像 ID 或浮动标签。

```sh
sudo python3 deploy/aliyun/rc.py init
sudoedit /etc/logan-rc/go.env /etc/logan-rc/images.json
```

init 拒绝覆盖已有目录。生成的 go.env 使用原始值，不加引号。填入 RDS 连接、独立命名空间、OSS 区域、HTTPS 端点及凭据。images.json 的 go 和 ui 均填写完整的 repository@sha256 摘要引用。主目录、环境文件、版本文件由 root 私有，data、secrets 和密钥文件由容器 UID 10001 私有，目录权限 0700，文件权限 0600。init 随机生成工作台登录令牌，位于 secrets/workbench-auth.json，勿复制进日志或工单。

默认可手工导入。接入 SDK 时，在首次部署前按[工作台配置](../README.md)配置独立 sdkClients，填写 id、appId、projectId、environment、platforms 及独立随机 token，至少 32 字符。Native 需配置匹配的 16 字节密钥和 IV 的 Base64，Web 需启用协议并放置匹配的 web-rsa.pem。不要将工作台令牌下发到客户端。

## 操作入口

```sh
sudo python3 deploy/aliyun/rc.py check
sudo python3 deploy/aliyun/rc.py deploy
sudo python3 deploy/aliyun/rc.py status
```

check 校验权限、模板填写、RDS TLS 参数、OSS 端点、授权、Docker 容器归属、端口和 Compose 合并结果。不发送云端读写请求。deploy 在拉取两个镜像并确认可用后启动服务。status 输出运行版本与上一个版本并核对镜像、容器内部 /workbench-healthz、网关 /workbench/ 页面和未登录工作台 API 的 401。兼容业务的 /readyz 仍是独立门槛。上线前需用受控样本验证授权读取、SDK 写入、原包下载和回执。

## 更新及回滚

只适用于已验证前后版本数据格式兼容的镜像更新。先按[部署说明](../README.md)停外部写入、等待任务结束并完成可恢复备份。应用重建期间会短暂中断。仅修改 images.json 的目标摘要，然后执行更新。

```sh
sudoedit /etc/logan-rc/images.json
sudo python3 deploy/aliyun/rc.py update
sudo python3 deploy/aliyun/rc.py status
```

如需主动回退，执行以下命令。回退使用本机保留的上一对镜像，无需改 images.json 或访问镜像仓库。

```sh
sudo python3 deploy/aliyun/rc.py rollback
sudo python3 deploy/aliyun/rc.py status
```

- 拉取失败时不切换。更新后探测失败会恢复切换前的镜像并返回非零退出码。首次启动失败只停止并移除本项目容器，保留持久化数据。
- state.json 原子记录当前、上一对镜像及未完成切换。切换中断或自动恢复失败时先排查容量、镜像、配置和数据库，再执行 rollback 恢复切换前状态。不要手工删除状态或清理历史镜像。成功回退后再次 rollback 会交换两版，下一次 update 仍读取 images.json。
- 不回滚 RDS、OSS、凭据或结构变更。环境、密钥或 Compose 内容发生变化时拒绝切换，需恢复原配置并单独安排配置迁移。授权轮换和过期会话凭据需要独立运维流程。禁止为了应用回滚覆盖切换后的新写入。
- 所有命令支持 --root 指定同一个仓库外私有绝对目录。不要把同一实例分给多个目录管理。失败时只显示简要原因，诊断时避免输出完整 Docker inspect、Compose 展开配置和密钥。

## 本地复验

运行 `python3 deploy/aliyun/test_rc.py`。发布状态测试使用模拟引擎，Compose 配置测试使用本机 Docker CLI。2026-12-16 另在 Linux 虚拟机用临时配置通过检查，使用当前代码覆盖本地验证镜像，以文件存储启动 Go 和 Nginx，探测成功。停止 Go 后检测到故障，重新创建两项服务后恢复。未连接真实 ACR、RDS 或 OSS，未执行生产切换。
