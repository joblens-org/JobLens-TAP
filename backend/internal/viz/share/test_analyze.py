"""运行：python3 -m unittest discover -s backend/internal/viz/share -p 'test_analyze.py'。"""
import importlib.util
import json
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

SCRIPT = Path(__file__).parent / 'scripts' / 'joblens_analyze.py'


class AnalysisTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        spec = importlib.util.spec_from_file_location('joblens_analyze', SCRIPT)
        cls.analyze = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(cls.analyze)

    def test_unflatten_restores_indexed_arrays_and_nested_values(self):
        data = self.analyze.unflatten({'data.process_data.0.pid': 12,
                                       'data.process_data.0.name': 'worker',
                                       'data.process_data.1.pid': 13,
                                       'data.summary.cpuPercent': 75})
        self.assertEqual(data, {'data': {'process_data': [{'pid': 12, 'name': 'worker'}, {'pid': 13}],
                                         'summary': {'cpuPercent': 75}}})
        self.assertEqual(self.analyze.flatten(data), {'data.process_data.0.pid': 12,
                                                        'data.process_data.0.name': 'worker',
                                                        'data.process_data.1.pid': 13,
                                                        'data.summary.cpuPercent': 75})

    def test_bucket_ranges_match_documented_boundaries(self):
        for idx, expected in {0: (0, 1), 1: (1, 11), 10: (91, 100),
                              11: (100, 200), 19: (900, 1000), 20: (1000, 2000),
                              28: (9000, 10000), 29: (10000, 20000),
                              37: (90000, 100000), 38: (100000, 200000),
                              46: (900000, 1000000), 47: (1000000, None)}.items():
            self.assertEqual(self.analyze.latency_bucket_us(idx), expected)
        with self.assertRaises(ValueError):
            self.analyze.latency_bucket_us(48)

    def test_groups_by_host_and_time_without_double_counting_summary(self):
        records = [{'cluster': 'c', 'job': '1.0', 'collector': 'cpumem', 'host': host,
                    'time': '2026-09-24T00:00:00+08:00',
                    'fields': {'data.summary.cpuPercent': 200,
                               'data.process_data.0.cpuPercent': 200}}
                   for host in ('node-a', 'node-b')]
        series = self.analyze.analyze(records)
        self.assertEqual(len(series), 2)
        self.assertEqual([s['samples'][0]['cpuPercent'] for s in series], [200, 200])
        self.assertEqual(series[0]['samples'][0]['time'], '2026-09-23T16:00:00Z')

    def test_io_counters_diff_without_summing_snapshots_or_reset(self):
        values = (10, 14, 2)
        records = [{'cluster': 'c', 'job': '1.0', 'collector': 'new_io_usage', 'host': 'h',
                    'time': f'2026-09-24T00:00:0{i}Z',
                    'fields': {'data.job_total.syscw': n,
                               'data.processes.0.syscw': n,
                               'data.job_latency.write_hist.0': n}}
                   for i, n in enumerate(values)]
        samples = self.analyze.analyze(records)[0]['samples']
        self.assertEqual([s['syscw'] for s in samples], [10, 14, 2])
        self.assertEqual([s['syscw_delta'] for s in samples], [None, 4, None])
        self.assertEqual([s['write_hist_delta'][0] if s['write_hist_delta'] else None
                          for s in samples], [None, 4, None])
        self.assertTrue(samples[2]['counter_reset'])

    def test_combine_windows_deduplicates_only_identical_shared_boundary_rows(self):
        base = {'cluster': 'c', 'job': '1.0', 'collector': 'cpumem', 'host': 'h',
                'time': '2026-09-24T01:00:00Z', 'fields': {'data.summary.cpuPercent': 3}}
        conflict = base | {'fields': {'data.summary.cpuPercent': 4}}
        combined = self.analyze.combine_windows([[base, base], [base, conflict]])
        self.assertEqual(combined, [base, base, conflict])

    def test_cli_rejects_malformed_records_without_traceback(self):
        with tempfile.TemporaryDirectory() as tmp:
            src = Path(tmp) / 'malformed.json'
            src.write_text('{"records":[123],"pagination":null}')
            completed = subprocess.run([sys.executable, str(SCRIPT), str(src)], capture_output=True, text=True)
            self.assertEqual(completed.returncode, 1)
            self.assertNotIn('Traceback', completed.stderr)
            self.assertEqual(completed.stdout, '')

    def test_cli_rejects_malformed_time_without_traceback(self):
        with tempfile.TemporaryDirectory() as tmp:
            src = Path(tmp) / 'malformed-time.json'
            src.write_text(json.dumps({'records': [{'cluster': 'c', 'job': '1.0',
                                                    'collector': 'cpumem', 'host': 'h',
                                                    'time': 123, 'fields': {}}],
                                       'pagination': {}}))
            completed = subprocess.run([sys.executable, str(SCRIPT), str(src)], capture_output=True, text=True)
            self.assertEqual(completed.returncode, 1)
            self.assertNotIn('Traceback', completed.stderr)

    def test_cli_reads_fetch_output(self):
        with tempfile.TemporaryDirectory() as tmp:
            src = Path(tmp) / 'input.json'
            src.write_text(json.dumps({'records': [{'cluster': 'c', 'job': '1.0', 'collector': 'cpumem',
                                                     'host': 'h', 'time': '2026-09-24T00:00:00Z',
                                                     'fields': {'data.process_data.0.cpuPercent': 5}}],
                                       'pagination': {'truncated': False}}))
            completed = subprocess.run([sys.executable, str(SCRIPT), str(src)], capture_output=True, text=True)
            self.assertEqual(completed.returncode, 0, completed.stderr)
            self.assertEqual(json.loads(completed.stdout)['groups'][0]['samples'][0]['cpuPercent'], 5)


if __name__ == '__main__':
    unittest.main()
