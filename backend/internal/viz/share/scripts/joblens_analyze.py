#!/usr/bin/env python3
"""只读分析 joblens_fetch.py 的原始记录；仅使用 Python 3.11+ 标准库。"""
from __future__ import annotations

import argparse
import json
import sys
from collections import Counter, defaultdict
from datetime import datetime, timezone
from pathlib import Path
from typing import Any


def flatten(data: Any, prefix: str = '') -> dict[str, Any]:
    """展开对象与数组；空容器保留，方便做本地往返检查。"""
    if isinstance(data, dict) and data:
        return {key: value for name, item in data.items()
                for key, value in flatten(item, f'{prefix}.{name}' if prefix else name).items()}
    if isinstance(data, list) and data:
        return {key: value for index, item in enumerate(data)
                for key, value in flatten(item, f'{prefix}.{index}' if prefix else str(index)).items()}
    return {prefix: data}


def unflatten(fields: dict[str, Any]) -> dict[str, Any]:
    """将 data.process_data.0.pid 恢复为 data.process_data[0].pid。"""
    root: dict[str, Any] = {}
    for path, value in fields.items():
        parts = path.split('.')
        if not all(parts) or parts[0].isdigit():
            raise ValueError(f'invalid field path: {path}')
        node: Any = root
        for index, part in enumerate(parts):
            last = index == len(parts) - 1
            following_list = not last and parts[index + 1].isdigit()
            if isinstance(node, list):
                if not part.isdigit():
                    raise ValueError(f'invalid array index: {path}')
                slot = int(part)
                if slot > 1_000_000:
                    raise ValueError(f'array index too large: {path}')
                while len(node) <= slot:
                    node.append(None)
                if last:
                    if node[slot] is not None:
                        raise ValueError(f'conflicting field path: {path}')
                    node[slot] = value
                else:
                    if node[slot] is None:
                        node[slot] = [] if following_list else {}
                    node = node[slot]
            elif isinstance(node, dict):
                if last:
                    if part in node:
                        raise ValueError(f'conflicting field path: {path}')
                    node[part] = value
                else:
                    if part not in node:
                        node[part] = [] if following_list else {}
                    node = node[part]
            else:
                raise ValueError(f'conflicting field path: {path}')
    return root


def latency_bucket_us(index: int) -> tuple[int, int | None]:
    """有效时延桶 0..47，单位 µs，右端开区间。"""
    if index == 0:
        return 0, 1
    if 1 <= index <= 10:
        return 1 + (index - 1) * 10, min(1 + index * 10, 100)
    for start, width, base in ((11, 100, 100), (20, 1000, 1000),
                               (29, 10000, 10000), (38, 100000, 100000)):
        if start <= index <= start + 8:
            low = base + (index - start) * width
            return low, low + width
    if index == 47:
        return 1_000_000, None
    raise ValueError('latency bucket must be 0..47')


def utc(value: str) -> datetime:
    parsed = datetime.fromisoformat(value.replace('Z', '+00:00'))
    if parsed.tzinfo is None:
        raise ValueError('record time must include timezone')
    return parsed.astimezone(timezone.utc)


def delta(current: int | None, previous: int | None) -> tuple[int | None, bool]:
    if current is None or previous is None:
        return None, False
    if current < previous:
        return None, True
    return current - previous, False


def histogram_delta(current: list[int] | None, previous: list[int] | None) -> tuple[list[int] | None, bool]:
    if current is None or previous is None:
        return None, False
    if len(current) != len(previous) or any(a < b for a, b in zip(current, previous)):
        return None, True
    return [a - b for a, b in zip(current, previous)], False


def number(value: Any) -> int | float | None:
    return value if isinstance(value, (int, float)) and not isinstance(value, bool) else None


def metric(data: dict[str, Any], key: str, *, total: str = 'summary') -> int | float | None:
    summary = data.get(total)
    if isinstance(summary, dict) and number(summary.get(key)) is not None:
        return number(summary[key])
    details = data.get('process_data')
    if not isinstance(details, list):
        return None
    values = [number(item.get(key)) for item in details if isinstance(item, dict)]
    values = [value for value in values if value is not None]
    return sum(values) if values else None


def combine_windows(windows: list[list[dict[str, Any]]]) -> list[dict[str, Any]]:
    """只消除相邻文件共享边界上的完整相同记录，保留重复次数与冲突。"""
    merged: list[dict[str, Any]] = []
    previous: list[dict[str, Any]] = []
    for window in windows:
        if not previous or not window:
            merged.extend(window)
            previous = window
            continue
        end = max(utc(row['time']) for row in previous)
        start = min(utc(row['time']) for row in window)
        duplicates = Counter(json.dumps(row, sort_keys=True, ensure_ascii=False)
                             for row in previous if utc(row['time']) == end) if end == start else Counter()
        for row in window:
            identity = json.dumps(row, sort_keys=True, ensure_ascii=False)
            if utc(row['time']) == start and duplicates[identity]:
                duplicates[identity] -= 1
            else:
                merged.append(row)
        previous = window
    return merged


def analyze(records: list[dict[str, Any]]) -> list[dict[str, Any]]:
    """按集群、作业、采集器、主机分组；每组独立计算时间差分。"""
    groups: dict[tuple[str, str, str, str], list[tuple[datetime, dict[str, Any]]]] = defaultdict(list)
    for row in records:
        fields = row.get('fields', {})
        if not isinstance(fields, dict):
            raise ValueError('fields must be an object')
        data = unflatten({k: v for k, v in fields.items() if k.startswith('data.')}).get('data', {})
        key = tuple(str(row[k]) for k in ('cluster', 'job', 'collector', 'host'))
        groups[key].append((utc(row['time']), data))
    result = []
    for key, observations in sorted(groups.items()):
        previous_count: int | None = None
        previous_hist: list[int] | None = None
        samples = []
        for when, data in sorted(observations, key=lambda item: item[0]):
            sample: dict[str, Any] = {'time': when.isoformat().replace('+00:00', 'Z')}
            collector = key[2]
            if collector == 'cpumem':
                sample['cpuPercent'] = metric(data, 'cpuPercent')
                sample['mem_rss_kb'] = metric(data, 'mem_rss_kb')
            elif collector == 'new_io_usage':
                total = data.get('job_total', {})
                count = total.get('syscw') if isinstance(total, dict) else None
                count = count if isinstance(count, int) and not isinstance(count, bool) else None
                latency = data.get('job_latency', {})
                hist = latency.get('write_hist') if isinstance(latency, dict) else None
                hist = hist if isinstance(hist, list) and all(isinstance(v, int) and v >= 0 for v in hist) else None
                diff, reset_count = delta(count, previous_count)
                diff_hist, reset_hist = histogram_delta(hist, previous_hist)
                sample.update(syscw=count, syscw_delta=diff, write_hist_delta=diff_hist,
                              counter_reset=reset_count or reset_hist)
                previous_count, previous_hist = count, hist
            elif collector == 'fs_metadata':
                sample['job_metadata_ops_total'] = data.get('job_metadata_ops_total')
                sample['job_metadata_ops_rate'] = data.get('job_metadata_ops_rate')
            samples.append(sample)
        result.append(dict(zip(('cluster', 'job', 'collector', 'host'), key)) | {'samples': samples})
    return result


def main() -> int:
    parser = argparse.ArgumentParser(description='按集群/作业/采集器/主机/时间分析 JobLens 原始数据')
    parser.add_argument('files', type=Path, nargs='+', help='按时间先后传入的 joblens_fetch.py JSON 文件')
    args = parser.parse_args()
    try:
        windows = []
        for path in args.files:
            with path.open(encoding='utf-8') as stream:
                payload = json.load(stream, parse_constant=lambda _: (_ for _ in ()).throw(ValueError('non-finite JSON')))
            if not isinstance(payload, dict) or not isinstance(payload.get('records'), list):
                raise ValueError('expected fetch output with records array')
            if not all(isinstance(row, dict) for row in payload['records']):
                raise ValueError('records must contain objects')
            pagination = payload.get('pagination', {})
            if not isinstance(pagination, dict):
                raise ValueError('pagination must be an object')
            if pagination.get('truncated'):
                raise ValueError('truncated fetch output')
            windows.append(payload['records'])
        json.dump({'groups': analyze(combine_windows(windows))}, sys.stdout, ensure_ascii=False, allow_nan=False)
        sys.stdout.write('\n')
    except (OSError, ValueError, TypeError, KeyError, AttributeError) as exc:
        # 原始记录中可能有敏感路径；只回显错误类型。
        print(f'joblens-analyze: {type(exc).__name__}; result not complete', file=sys.stderr)
        return 1
    return 0


if __name__ == '__main__':
    raise SystemExit(main())
