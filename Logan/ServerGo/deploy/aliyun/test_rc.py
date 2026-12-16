"""Use disposable files and a simulated engine. No network calls or Docker writes."""
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

import rc


def pair(char):
    return {k: 'registry.invalid/' + k + '@sha256:' + char*64 for k in ('go','ui')}


class FakeStack:
    def __init__(self, root):
        self.root = root
        self.live = {}
        self.faults = []
        self.calls = []

    def config(self, target):
        rc.images(target)

    def inventory(self):
        return self.live.copy()

    def docker(self, *args):
        self.calls.append(args)

    def compose(self, target, command, *args):
        self.calls.append(command)
        if command == 'rm':
            self.live.clear()

    def ready(self, target):
        self.calls.append('ready')

    def activate(self, target):
        self.calls.append(target)
        self.live = {'logan-go':target['go'], 'nginx':target['ui']}
        if self.faults:
            raise self.faults.pop(0)


class Release(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.stack = FakeStack(self.root)
        self.state = self.root/'state.json'
        self.target = self.root/'images.json'
        for name, value in [('private',None),('validate','v1')]:
            mock = patch.object(rc,name,return_value=value)
            mock.start()
            self.addCleanup(mock.stop)
        sockets = patch.object(rc.socket,'socket')
        sockets.start()
        self.addCleanup(sockets.stop)

    def apply(self, action, version='a'):
        self.target.write_text(json.dumps(pair(version)))
        rc.release(self.stack, action, 'v1')

    def test_update_and_offline_rollback(self):
        self.apply('check')
        self.assertEqual(self.stack.calls, [])
        self.apply('deploy')
        self.apply('update','b')
        self.stack.calls.clear()
        self.target.unlink()
        rc.release(self.stack,'rollback','v1')
        self.assertNotIn('pull', self.stack.calls)
        self.assertEqual(json.loads(self.state.read_text())['current'], pair('a'))
        self.assertEqual(self.stack.live['nginx'], pair('a')['ui'])

    def test_failed_update_recovers(self):
        self.apply('deploy')
        self.stack.faults = [rc.Failure()]
        with self.assertRaises(rc.Failure):
            self.apply('update','b')
        self.assertEqual(self.stack.live['logan-go'], pair('a')['go'])
        self.assertNotIn('pending',json.loads(self.state.read_text()))

    def test_interrupted_or_double_failure(self):
        self.apply('deploy')
        self.stack.faults = [rc.Failure(),rc.Failure()]
        with self.assertRaises(rc.Failure):
            self.apply('update','b')
        with self.assertRaises(rc.Failure):
            self.apply('update','c')
        self.apply('rollback')
        self.assertEqual(self.stack.live['nginx'], pair('a')['ui'])

    def test_first_failure(self):
        self.stack.faults = [rc.Failure()]
        with self.assertRaises(rc.Failure):
            self.apply('deploy')
        self.assertEqual(self.stack.live,{})
        self.apply('deploy')

    def test_preflight_refusal(self):
        with self.assertRaises(rc.Failure):
            self.apply('deploy','x')
        self.apply('deploy')
        before = self.state.read_bytes()
        with self.assertRaises(rc.Failure):
            rc.release(self.stack,'update','drift')
        with patch.object(self.stack,'compose',side_effect=rc.Failure()):
            with self.assertRaises(rc.Failure):
                self.apply('update','b')
        self.assertEqual(before,self.state.read_bytes())
        self.assertEqual(self.stack.live['nginx'],pair('a')['ui'])


class Config(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)/'config'
        with patch.object(rc.os,'chown'):
            rc.init(self.root)
        mock = patch.object(rc,'private')
        mock.start()
        self.addCleanup(mock.stop)
        self.env = self.root/'go.env'
        self.raw = self.env.read_text().replace('CHANGE_ME','sample')

    def test_templates_and_unsafe_overrides(self):
        with self.assertRaises(rc.Failure):
            rc.validate(self.root)
        self.env.write_text(self.raw)
        self.assertTrue(rc.validate(self.root))
        for bad in [self.raw.replace('tls=true','tls=false'),
                    self.raw.replace('https://','http://'),
                    self.raw + 'WORKBENCH_NAMESPACE=another',
                    self.raw + 'WORKBENCH_NATIVE_KEY_BASE64=AA==']:
            self.env.write_text(bad)
            with self.assertRaises(rc.Failure):
                rc.validate(self.root)

    def test_real_compose_config(self):
        import shutil
        if not shutil.which('docker'):
            self.skipTest('Docker CLI required')
        self.env.write_text(self.raw)
        rc.Stack(self.root).config(pair('a'))


if __name__ == '__main__':
    unittest.main()
