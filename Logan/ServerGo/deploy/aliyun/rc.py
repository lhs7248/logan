#!/usr/bin/env python3
"""Single-host, workbench-only release controller. Run on the target ECS."""
import argparse
import base64
import fcntl
import hashlib
import http.client
import json
import os
from pathlib import Path
import re
import secrets
import socket
import stat
import subprocess
import sys
import time

HERE = Path(__file__).resolve().parent
FILES = [HERE.parent / 'compose.go.yaml', HERE.parent / 'compose.workbench.yaml', HERE / 'compose.yaml']
PROJECT = 'logan-aliyun-rc'
PORT = 8092


class Failure(Exception):
    pass


def require(ok, message):
    if not ok:
        raise Failure(message)


def init(root):
    root.mkdir(mode=0o700, parents=True, exist_ok=False)
    for name in ('data', 'secrets'):
        folder = root / name
        folder.mkdir(mode=0o700)
        os.chown(folder, 10001, 10001)
    for name in ('go.env', 'images.json', 'workbench-auth.json'):
        path = root / ('secrets' if name.endswith('auth.json') else '') / name
        content = (HERE / (name + '.example')).read_text()
        if name.endswith('auth.json'):
            content = content.replace('CHANGE_ME', secrets.token_hex(32))
        path.write_text(content)
        if name.endswith('auth.json'):
            os.chown(path, 10001, 10001)


def private(path, uid=0, directory=False):
    st = path.lstat()
    kind = stat.S_ISDIR if directory else stat.S_ISREG
    require(kind(st.st_mode) and st.st_uid == uid and not st.st_mode & 0o077,
            '检查权限和所有者 ' + path.name)


def images(pair):
    require(isinstance(pair, dict) and set(pair) == {'go', 'ui'} and all(
        isinstance(v, str) and re.fullmatch(r'[a-z0-9.-]+(?::[0-9]+)?/[a-z0-9._/-]+@sha256:[0-9a-f]{64}', v)
        for v in pair.values()), '两个镜像均须提供仓库地址和 sha256 摘要')
    return pair


def validate(root):
    private(root, directory=True)
    private(root / 'data', 10001, True)
    private(root / 'secrets', 10001, True)
    private(root / 'go.env')
    auth = root / 'secrets/workbench-auth.json'
    private(auth, 10001)
    cfg = json.loads(auth.read_text())
    require(cfg['projects'] and cfg['tokens'] and all(len(t['token']) >= 32 for t in cfg['tokens']),
            '检查工作台项目及凭据')
    projects = {p['id'] for p in cfg['projects']}
    require(len(projects) == len(cfg['projects']) and all(projects), '项目标识缺失或重复')
    clients = cfg.get('sdkClients', [])
    tokens = [item['token'] for item in cfg['tokens'] + clients]
    require(len(tokens) == len(set(tokens)) and all(isinstance(t,str) and len(t) >= 32 for t in tokens),
            '令牌过短或重复')
    for item in cfg['tokens']:
        require(item['actor'].strip() and item['projects'] and all(
            project in projects and role in ('viewer','investigator','reviewer','admin')
            for project,role in item['projects'].items()), '检查用户及项目授权')
    require(len({c['id'] for c in clients}) == len(clients), 'SDK 客户端重复')
    for client in clients:
        require(client['projectId'] in projects and client['id'] and client['appId'] and client['environment']
                and client['platforms'] and set(client['platforms']) <= {'android','ios','web'},
                '检查 SDK 项目、应用及平台')
    env = {}
    for line in (root / 'go.env').read_text().splitlines():
        if not line or line.startswith('#'):
            continue
        k, sep, v = line.partition('=')
        require(sep and k not in env and re.fullmatch(r'WORKBENCH_[A-Z0-9_]+|LOGAN_ENV', k)
                and 'CHANGE_ME' not in v and v == v.strip(), 'go.env 存在重复、非法或未填写的配置')
        env[k] = v
    require(env.get('LOGAN_ENV') == 'development' and not env.get('WORKBENCH_PROFILE'),
            '此入口仅用于独立工作台联调')
    dsn = env.get('WORKBENCH_MYSQL_DSN', '')
    require(re.fullmatch(r'[^:]+:.+@tcp\([a-zA-Z0-9.-]+:\d+\)/[\w-]+\?.+', dsn)
            and [p for p in dsn.split('?')[-1].split('&') if p.startswith('tls=')] == ['tls=true']
            and env.get('WORKBENCH_NAMESPACE'), '需要 RDS DSN、tls=true 和独立命名空间')
    region = env.get('WORKBENCH_OSS_REGION', '')
    require(env.get('WORKBENCH_RAW_STORAGE') == 'oss' and re.fullmatch('[a-z0-9-]+', region)
            and env.get('WORKBENCH_OSS_ENDPOINT') in {
                'https://oss-' + region + suffix + '.aliyuncs.com' for suffix in ('', '-internal')}
            and all(env.get('WORKBENCH_OSS_' + key) for key in ('BUCKET','ACCESS_KEY_ID','ACCESS_KEY_SECRET')),
            '检查阿里云 OSS 区域、端点、桶和凭据')
    platforms = {p for client in cfg.get('sdkClients', []) for p in client['platforms']}
    if platforms & {'android','ios'} or any(env.get('WORKBENCH_NATIVE_'+k+'_BASE64') for k in ('KEY','IV')):
        for key in ('KEY','IV'):
            require(len(base64.b64decode(env.get('WORKBENCH_NATIVE_'+key+'_BASE64',''), validate=True)) == 16,
                    'Native 需要 16 字节密钥及 IV')
    if 'web' in platforms or env.get('WORKBENCH_WEB_PROTOCOL_ENABLED') == 'true':
        require(env.get('WORKBENCH_WEB_PROTOCOL_ENABLED') == 'true' and
                env.get('WORKBENCH_WEB_PRIVATE_KEY_FILE') == '/run/logan-secrets/web-rsa.pem', '检查 Web 解密配置')
        private(root / 'secrets/web-rsa.pem', 10001)
    fingerprint = hashlib.sha256()
    for path in FILES + [root / 'go.env'] + sorted((root / 'secrets').iterdir()):
        if path.parent == root / 'secrets':
            private(path, 10001)
        fingerprint.update(path.name.encode() + hashlib.sha256(path.read_bytes()).digest())
    return fingerprint.hexdigest()


def save(path, state):
    tmp = path.with_suffix('.tmp')
    with tmp.open('w') as file:
        json.dump(state, file)
        file.flush()
        os.fsync(file.fileno())
    os.replace(tmp, path)


class Stack:
    def __init__(self, root):
        self.root = root
        self.owner = hashlib.sha256(str(root).encode()).hexdigest()
        self.env = dict(PATH=os.environ['PATH'], HOME=os.environ['HOME'], DOCKER_HOST='unix:///var/run/docker.sock')
        self.env.update(LOGAN_GO_ENV_FILE=str(root/'go.env'), LOGAN_GO_SECRET_DIR=str(root/'secrets'),
                        LOGAN_WORKBENCH_DATA_DIR=str(root/'data'), LOGAN_RC_OWNER=self.owner)

    def docker(self, *args, timeout=300):
        # Compose output and diagnostics may contain raw credentials.
        try:
            return subprocess.run(['docker', *args], env=self.env, stdout=subprocess.PIPE,
                                  stderr=subprocess.PIPE, check=True, timeout=timeout).stdout.decode()
        except (subprocess.CalledProcessError, subprocess.TimeoutExpired):
            raise Failure('Docker 命令失败或超时 ' + args[0]) from None

    def compose(self, pair, *args):
        self.env.update(LOGAN_GO_IMAGE=pair['go'], LOGAN_WORKBENCH_UI_IMAGE=pair['ui'])
        files = [arg for path in FILES for arg in ('-f', str(path))]
        return self.docker('compose', '--env-file', '/dev/null', '-p', PROJECT, *files, *args)

    def config(self, pair):
        spec = json.loads(self.compose(images(pair), 'config', '--format', 'json'))['services']
        port, = spec['nginx']['ports']
        require(set(spec) == {'logan-go','nginx'} and not spec['logan-go'].get('ports')
                and port['host_ip'] == '127.0.0.1' and int(port['published']) == PORT
                and all('build' not in spec[k] and spec[k]['image'] == pair[v]
                        for k,v in [('logan-go','go'),('nginx','ui')]), 'Compose 暴露端口或镜像配置异常')

    def inventory(self):
        lines = self.docker('ps','-a','--filter','label=com.docker.compose.project='+PROJECT,
                            '--format','{{.ID}}').splitlines()
        result = {}
        for cid in lines:
            cfg = json.loads(self.docker('inspect','--format','{{json .Config}}',cid))
            labels = cfg['Labels']
            name = labels.get('com.docker.compose.service')
            require(labels.get('io.logan.rc.owner') == self.owner and name in ('nginx','logan-go')
                    and name not in result, '发现非本目录管理的容器或重复实例')
            result[name] = cfg['Image']
        return result

    def ready(self, pair):
        require(self.inventory() == {'logan-go':pair['go'],'nginx':pair['ui']}, '运行镜像不匹配')
        self.compose(pair,'exec','-T','logan-go','wget','-q','-T','3','-O','/dev/null',
                     'http://127.0.0.1:8080/workbench-healthz')
        for path, status, marker in [('/workbench/',200,b'app.js'),
                                     ('/logan-web/api/workbench/v1/workspace',401,b'UNAUTHENTICATED')]:
            conn = http.client.HTTPConnection('127.0.0.1',PORT,timeout=5)
            try:
                conn.request('GET',path)
                res = conn.getresponse()
                require(res.status == status and marker in res.read(65536), '网关探测失败 '+path)
            finally:
                conn.close()

    def activate(self, pair):
        print('切换应用镜像并检查工作台', flush=True)
        self.compose(pair,'up','-d','--no-build','--pull','never','--force-recreate','--wait','--wait-timeout','120')
        for attempt in range(12):
            try:
                self.ready(pair)
                return
            except (Failure, OSError, http.client.HTTPException):
                if attempt == 11:
                    raise Failure('工作台健康检查失败') from None
                time.sleep(2)


def release(stack, action, fingerprint):
    path = stack.root / 'state.json'
    state = json.loads(path.read_text()) if path.exists() else {}
    old = state.get('current')
    previous = state.get('previous')
    pending = state.get('pending')
    require(not state or state['config'] == fingerprint, '配置已变化，请恢复部署时配置，单独评审配置迁移')
    live = stack.inventory()
    if pending:
        require(action == 'rollback', '上次切换未完成，请执行 rollback')
        stack.config(pending)
        if old:
            stack.config(old)
            stack.activate(old)
        elif live:
            stack.compose(pending, 'stop')
            stack.compose(pending, 'rm', '-f')
        del state['pending']
        save(path, state if old else {})
        return
    if old:
        stack.config(old)
        require(live == {'logan-go':old['go'],'nginx':old['ui']} or action == 'rollback',
                '运行镜像与版本记录不一致')
    else:
        require(not live, '现有容器没有对应版本记录')
        with socket.socket() as probe:
            try:
                probe.bind(('127.0.0.1',PORT))
            except OSError:
                raise Failure('本机网关端口 8092 不可用') from None
    if action == 'status':
        require(old, '尚未部署')
        stack.ready(old)
        print(json.dumps({'current':old, 'previous':previous}))
        return
    if action == 'rollback':
        require(previous, '没有可回滚的版本')
        target = previous
    else:
        private(stack.root/'images.json')
        target = json.loads((stack.root/'images.json').read_text())
    stack.config(target)
    if action == 'check':
        if old:
            stack.ready(old)
        print('配置和 Docker 检查通过，未验证远端镜像、RDS 或 OSS 读写')
        return
    require((action == 'deploy') == (not old), '首次请使用 deploy，已有部署请使用 update')
    if target == old:
        stack.ready(old)
        print('镜像未变化')
        return
    if action != 'rollback':
        print('拉取两个镜像', flush=True)
        stack.compose(target,'pull')
    for pair in [target, old]:
        if pair:
            for image in pair.values():
                stack.docker('image','inspect',image)
    require(stack.inventory() == live and validate(stack.root) == fingerprint, '切换前环境发生变化')
    state.update(config=fingerprint, pending=target)
    save(path,state)
    try:
        stack.activate(target)
    except (Failure, OSError, http.client.HTTPException):
        if old:
            print('切换失败，正在恢复原镜像', flush=True)
            stack.activate(old)
        elif stack.inventory():
            stack.compose(target,'stop')
            stack.compose(target,'rm','-f')
        del state['pending']
        save(path,state if old else {})
        raise Failure('切换失败，已恢复原应用状态，未撤销数据写入') from None
    save(path,dict(config=fingerprint,current=target,previous=old))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('action', choices=['init','check','deploy','update','rollback','status'])
    parser.add_argument('--root', type=Path, default=Path('/etc/logan-rc'))
    args = parser.parse_args()
    os.umask(0o077)
    require(os.geteuid() == 0 and sys.platform == 'linux', '请在 Linux ECS 以 root 运行')
    root = args.root
    require(root.is_absolute() and root.resolve() == root and HERE.parents[3] not in root.parents
            and root != HERE.parents[3], '使用仓库外独立绝对目录，不允许符号链接')
    with open('/run/logan-aliyun-rc.lock','a') as lock:
        fcntl.flock(lock,fcntl.LOCK_EX | fcntl.LOCK_NB)
        if args.action == 'init':
            init(root)
            print('已初始化，请填写 go.env 和 images.json')
        else:
            release(Stack(root), args.action, validate(root))
            print(args.action, '完成')


if __name__ == '__main__':
    try:
        main()
    except Failure as error:
        sys.exit(str(error))
    except BlockingIOError:
        sys.exit('已有发布任务运行中')
    except (OSError, ValueError, KeyError, TypeError, AttributeError, http.client.HTTPException) as error:
        sys.exit('检查路径、配置格式和服务状态 ' + type(error).__name__)
