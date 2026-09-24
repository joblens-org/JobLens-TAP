"""用模拟调度器/API 执行 watcher，不访问集群或网络。"""
import json
import os
import shutil
import subprocess
import tempfile
import unittest
from pathlib import Path

WATCH = Path(__file__).parent / 'scripts' / 'joblens_watch.sh'


class WatchTests(unittest.TestCase):
    def test_running_job_collected_once_then_fetches_each_coverage_window(self):
        with tempfile.TemporaryDirectory() as home:
            home = Path(home)
            bin_dir = home / 'bin'
            bin_dir.mkdir()
            shutil.copy(WATCH, home / 'joblens_watch.sh')
            fetch = home / 'joblens_fetch.py'
            fetch.write_text('''import json,os,sys\na=sys.argv; open(os.environ['WATCH_LOG'],'a').write('fetch '+a[a.index('--collector')+1]+'\\n');open(a[a.index('--output')+1],'w').write(json.dumps({'records':[{'cluster':'IHEPCondor','job':'9848641.0','collector':a[a.index('--collector')+1],'host':'node','time':'2026-09-24T02:00:00Z','fields':{}}],'pagination':{'truncated':False}}))\n''')
            fake = {
                'condor_q': '''#!/bin/sh\nif [ -f "$WATCH_STATE" ]; then exit 1; else touch "$WATCH_STATE"; echo '[{"JobStatus":2}]'; fi\n''',
                'condor_history': '''#!/bin/sh\necho '[{"JobStatus":4}]'\n''',
                'sleep': '''#!/bin/sh\nif [ "$1" -gt 0 ]; then now=$(cat "$WATCH_CLOCK"); echo $((now + $1)) > "$WATCH_CLOCK"; fi\nexit 0\n''',
                'date': '''#!/bin/sh\nif [ "$1" = '+%s' ]; then cat "$WATCH_CLOCK"; else /bin/date "$@"; fi\n''',
                'curl': '''#!/bin/sh\nread -r line\ncase "$line" in
  */collect*) echo "collect@$(date +%s)" >> "$WATCH_LOG"; printf '%s\\n' "$WATCH_COLLECT_RESPONSE";;
  */coverage*) echo "coverage@$(date +%s)" >> "$WATCH_LOG"; if [ ! -f "$WATCH_BASELINE_STATE" ]; then touch "$WATCH_BASELINE_STATE"; echo '{"collectors":{}}'; else printf '%s\\n' "$WATCH_COVERAGE"; fi;;
  *) echo '{"status":"healthy"}';;
esac
''',
            }
            for name, content in fake.items():
                path = bin_dir / name
                path.write_text(content)
                path.chmod(0o755)
            coverage = {'collectors': {name: {'from': '2026-09-24T00:00:00Z',
                                             'to': '2026-09-24T02:00:00Z' if name == 'cpumem'
                                                   else '2026-09-24T00:10:00Z'}
                                       for name in ('cpumem', 'new_io_usage', 'fs_metadata', 'net')}}
            env = os.environ | {'PATH': f'{bin_dir}:{os.environ["PATH"]}', 'JOBLENS_BASE_URL': 'https://example.test',
                                'JOBLENS_TOKEN': 'secret-token', 'JOBLENS_TAIL_WAIT_SECONDS': '0',
                                'JOBLENS_POLL_SECONDS': '10', 'WATCH_STATE': str(home / 'state'),
                                'WATCH_LOG': str(home / 'events'), 'WATCH_COVERAGE': json.dumps(coverage),
                                'WATCH_BASELINE_STATE': str(home / 'baseline-served'),
                                'WATCH_CLOCK': str(home / 'clock'),
                                'WATCH_COLLECT_RESPONSE': json.dumps({'status': 'accepted', 'recorded': True})}
            (home / 'clock').write_text('1000')
            proc = subprocess.run(['bash', str(home / 'joblens_watch.sh'), 'IHEPCondor', '9848641.0',
                                   'condor', str(home / 'output')], env=env, capture_output=True, text=True, timeout=10)
            self.assertEqual(proc.returncode, 0, proc.stderr)
            events = (home / 'events').read_text().splitlines()
            collects = [e for e in events if e.startswith('collect@')]
            checks = [e for e in events if e.startswith('coverage@')]
            self.assertEqual(len(collects), 1)
            self.assertLess(events.index(checks[0]), events.index(collects[0]))
            self.assertGreaterEqual(int(checks[1].split('@')[1]) - int(collects[0].split('@')[1]), 10)
            self.assertTrue((home / 'output' / 'baseline-coverage.json').exists())
            self.assertTrue(json.loads((home / 'output' / 'new-sample-status.json').read_text())['confirmed'])
            self.assertEqual(len([event for event in events if event.startswith('fetch ')]), 6)
            self.assertEqual(len(list((home / 'output').glob('[0-9][0-9][0-9][0-9]-*.json'))), 5)
            self.assertEqual(json.loads((home / 'output' / 'collect.json').read_text())['recorded'], True)
            (home / 'state').unlink()
            (home / 'baseline-served').unlink()
            env['WATCH_COLLECT_RESPONSE'] = json.dumps({'status': 'accepted', 'recorded': False})
            bad = subprocess.run(['bash', str(home / 'joblens_watch.sh'), 'IHEPCondor', '9848641.0',
                                  'condor', str(home / 'failed-output')], env=env, capture_output=True, text=True, timeout=10)
            self.assertNotEqual(bad.returncode, 0, bad.stdout)
            self.assertIn('recorded', bad.stderr)
            self.assertFalse((home / 'failed-output' / 'coverage.json').exists())
            (home / 'state').unlink()
            (home / 'baseline-served').unlink()
            env['WATCH_COLLECT_RESPONSE'] = json.dumps({'status': 'accepted', 'recorded': True})
            env['WATCH_COVERAGE'] = '{"collectors":{}}'
            empty = subprocess.run(['bash', str(home / 'joblens_watch.sh'), 'IHEPCondor', '9848641.0',
                                    'condor', str(home / 'no-new-samples')], env=env,
                                   capture_output=True, text=True, timeout=10)
            self.assertEqual(empty.returncode, 2, empty.stderr)
            self.assertFalse(json.loads((home / 'no-new-samples' / 'new-sample-status.json').read_text())['confirmed'])
            self.assertFalse((home / 'no-new-samples' / 'new-sample.json').exists())


if __name__ == '__main__':
    unittest.main()
