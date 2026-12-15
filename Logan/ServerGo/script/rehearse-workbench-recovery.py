"""Offline recovery drill using only synthetic data and a fresh loopback MySQL."""
import json
import os
from pathlib import Path
import secrets
import shutil
import subprocess
import tempfile
import time

ROOT = Path(__file__).resolve().parents[1]


def run(*args, **kwargs):
    return subprocess.run(args, cwd=ROOT, check=True, **kwargs)


def drill(tmp, container, password):
    port = subprocess.check_output(['docker', 'port', container, '3306/tcp'], text=True).strip()
    if not port.startswith('127.0.0.1:') or not port.split(':')[1].isdigit():
        raise RuntimeError('unexpected MySQL port binding')
    docker = ['docker', 'exec', '-i', '-e', 'MYSQL_PWD', container]
    env = dict(os.environ, MYSQL_PWD=password, WORKBENCH_NAMESPACE='rehearsal',
               WORKBENCH_RAW_STORAGE='local')
    mysql = docker + ['mysql', '-uroot']
    for _ in range(90):
        if subprocess.run(mysql + ['-e', 'SELECT 1'], env=env, stdout=subprocess.DEVNULL,
                          stderr=subprocess.DEVNULL).returncode == 0:
            break
        time.sleep(1)
    else:
        raise RuntimeError('MySQL did not start')
    run(*mysql, '-e', 'CREATE DATABASE source_db; CREATE DATABASE restored_db', env=env)
    schema = ROOT / 'sql/workbench'
    for name in ['001_state.sql', '002_records.sql', '003_event_page.sql']:
        run(*mysql, 'source_db', env=env, input=(schema / name).read_bytes())
    verifier = tmp / 'verify'
    run('go', 'build', '-o', verifier, './cmd/workbench-verify')

    def select(db, phase):
        dsn = f'root:{password}@tcp({port})/{db}'
        env.update(WORKBENCH_MYSQL_DSN=dsn, LOGAN_TEST_WORKBENCH_MYSQL_DSN=dsn,
                   WORKBENCH_DATA_DIR=str(tmp / db), LOGAN_DRILL_PHASE=phase)

    def fixture():
        run('go', 'test', '-count=1', '-run', '^TestRecoveryDrillFixture$', './internal/workbench', env=env)

    def verify(*flags):
        return json.loads(run(verifier, *flags, env=env, stdout=subprocess.PIPE).stdout)

    select('source_db', 'seed')
    (tmp / 'source_db').mkdir(mode=0o700)
    fixture()
    source = verify()
    with (tmp / 'snapshot.sql').open('xb') as dump:
        run(*docker, 'mysqldump', '-uroot', '--single-transaction', '--hex-blob',
            '--set-gtid-purged=OFF', '--no-tablespaces', 'source_db', stdout=dump, env=env)
    shutil.copytree(tmp / 'source_db', tmp / 'restored_db')
    with (tmp / 'snapshot.sql').open('rb') as dump:
        run(*mysql, 'restored_db', stdin=dump, env=env)
    select('restored_db', 'restore')
    restored = verify('-expect', source['DatabaseSHA256'])
    if source != restored or restored['Events'] != 3 or restored['Verified'] != 1:
        raise RuntimeError('recovery report mismatch')
    raw, = (tmp / 'restored_db/raw-objects').glob('raw-*')
    original = raw.read_bytes()
    raw.write_bytes(b'X' + original[1:])
    failed = subprocess.run([verifier], env=env, capture_output=True)
    if failed.returncode == 0 or json.loads(failed.stdout)['Invalid'] != 1:
        raise RuntimeError('corrupt object accepted')
    raw.write_bytes(original)
    run(*mysql, 'restored_db', '-e', "UPDATE wb_event SET search_text='altered' LIMIT 1", env=env)
    mismatch = subprocess.run([verifier, '-expect', source['DatabaseSHA256']], env=env, capture_output=True)
    if mismatch.returncode == 0 or b'restore fingerprint mismatch' not in mismatch.stderr:
        raise RuntimeError('changed event projection not detected')
    with (tmp / 'snapshot.sql').open('rb') as dump:
        run(*mysql, 'restored_db', stdin=dump, env=env)
    verify('-expect', source['DatabaseSHA256'])
    fixture()
    print('Restored data verified, corruption rejected', restored)


if __name__ == '__main__':
    password = secrets.token_hex(20)
    container = subprocess.check_output(
        ['docker', 'run', '--rm', '-d', '-e', 'MYSQL_ROOT_PASSWORD', '-p', '127.0.0.1::3306', 'mysql:8.0'],
        env=dict(os.environ, MYSQL_ROOT_PASSWORD=password), text=True).strip()
    try:
        with tempfile.TemporaryDirectory() as directory:
            drill(Path(directory), container, password)
    finally:
        run('docker', 'stop', container)
