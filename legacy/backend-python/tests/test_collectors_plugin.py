"""采集器插件机制测试：Transform 类行为等价 + 注册表派生。"""
import os
import sys

sys.path.insert(0, os.path.join(os.path.dirname(__file__), "../.."))

from backend.collectors.base import (
    DirectTransform,
    SumConnectionsTransform,
    GpuSummaryTransform,
    NewIoTransform,
    IoLatencyTransform,
    FsMetaTransform,
)


# ---- DirectTransform ----

def test_direct_transform_reverses_to_ascending():
    t = DirectTransform("summary.cpuPercent")
    acc = t.init()
    # TAP 降序：先 11:00 再 10:00
    t.accumulate(acc, "2024-01-15T11:00:00Z", {}, {"cpuPercent": 55.0})
    t.accumulate(acc, "2024-01-15T10:00:00Z", {}, {"cpuPercent": 45.0})
    out = t.finalize(acc)
    assert out["timestamp"] == ["2024-01-15T10:00:00Z", "2024-01-15T11:00:00Z"]
    assert out["value"] == [45.0, 55.0]


def test_direct_transform_missing_field_defaults_zero():
    t = DirectTransform("summary.cpuPercent")
    acc = t.init()
    t.accumulate(acc, "t1", {}, {})
    out = t.finalize(acc)
    assert out["value"] == [0]


# ---- SumConnectionsTransform ----

def test_sum_connections_sums_fields():
    t = SumConnectionsTransform(["send_rate", "recv_rate"])
    acc = t.init()
    t.accumulate(acc, "t1", {}, {"connections": [
        {"send_rate": 100, "recv_rate": 200},
        {"send_rate": 50, "recv_rate": 150},
    ]})
    out = t.finalize(acc)
    assert out["value"]["send_rate"] == [150]
    assert out["value"]["recv_rate"] == [350]


def test_sum_connections_empty_gives_zero():
    t = SumConnectionsTransform(["send_rate", "recv_rate"])
    acc = t.init()
    t.accumulate(acc, "t1", {}, {"connections": []})
    out = t.finalize(acc)
    assert out["value"]["send_rate"] == [0]
    assert out["value"]["recv_rate"] == [0]


def test_files_stats_builds_fileio():
    t = NewIoTransform()
    acc = t.init()
    t.accumulate(acc, "t1",
                 {"job_total": {"wchar_speed": 100}, "files": [{
                     "path": "/data/f.txt", "total": {"rchar": 1024},
                     "processes": [{"pid": 1234, "rchar": 1024}],
                 }]}, {})
    out = t.finalize(acc)
    assert out["value"]["write_speed"] == [100]
    assert out["value"]["paths"] == ["/data/f.txt"]
    assert out["value"]["fileIO"]["/data/f.txt"]["1234"]["rchar"] == [1024]


# ---- GpuSummaryTransform ----

def test_gpu_summary_builds_devices():
    t = GpuSummaryTransform()
    acc = t.init()
    t.accumulate(acc, "t1", {}, {
        "gpu_count": 2, "total_gpu_mem_bytes": 100,
        "avg_gpu_util": 50.0, "avg_sm_util": 60.0, "avg_mem_bw_util": 70.0,
        "avg_gpu_mem_bw_util": 80.0, "total_mem_used_bytes": 90,
        "devices": [{"gpu_index": 0, "gpu_name": "A100",
                     "gpu_mem_total_bytes": 50, "process_type": "C",
                     "gpu_util": 45.0, "sm_util": 55.0, "mem_bw_util": 65.0,
                     "mem_used_bytes": 40, "gpu_mem_bw_util": 75.0}],
    })
    out = t.finalize(acc)
    assert out is not None
    assert out["summary"]["gpu_count"] == 2
    assert out["summary"]["avg_gpu_util"] == [50.0]
    assert out["devices"]["GPU0"]["gpu_name"] == "A100"
    assert out["devices"]["GPU0"]["gpu_util"] == [45.0]


def test_gpu_summary_empty_returns_none():
    t = GpuSummaryTransform()
    acc = t.init()
    assert t.finalize(acc) is None


def _new_io_record(rchar, wchar, syscr, syscw):
    return {
        "job_total": {
            "rchar": rchar, "wchar": wchar, "syscr": syscr, "syscw": syscw,
            "rchar_speed": rchar / 100.0, "wchar_speed": wchar / 100.0,
        },
        "job_latency": {"read_hist": [rchar], "write_hist": [wchar]},
        "files": [{
            "path": "/data/f.txt", "mount_point": "/data", "fs_type": "lustre", "pos": 4096,
            "total": {
                "rchar": rchar // 2, "wchar": wchar // 2, "syscr": syscr // 2,
                "syscw": syscw // 2, "rchar_speed": 6.0, "wchar_speed": 9.0,
            },
            "processes": [{
                "pid": 1234, "alive": True, "rchar": 300, "wchar": 500,
                "rchar_speed": 4.0, "wchar_speed": 5.0,
            }],
        }],
        "processes": [{
            "pid": 1234, "source": "alive", "alive": True, "rchar": rchar,
            "wchar": wchar, "syscr": syscr, "syscw": syscw,
            "rchar_speed": rchar / 100.0, "wchar_speed": wchar / 100.0,
        }],
    }


def test_new_io_transform_builds_stats_and_iops_in_ascending_order():
    t = NewIoTransform()
    acc = t.init()
    t.accumulate(acc, "2026-09-08T10:00:05Z", _new_io_record(1060, 2125, 130, 80), {})
    t.accumulate(acc, "2026-09-08T10:00:00Z", _new_io_record(1000, 2000, 100, 50), {})
    out = t.finalize(acc)
    assert out is not None

    assert out["timestamp"] == ["2026-09-08T10:00:00Z", "2026-09-08T10:00:05Z"]
    assert out["value"]["read_speed"] == [10.0, 10.6]
    assert out["value"]["write_speed"] == [20.0, 21.25]
    assert out["value"]["read_bytes_total"] == [1000, 1060]
    assert out["value"]["write_bytes_total"] == [2000, 2125]
    assert out["value"]["read_iops"] == [0, 6.0]
    assert out["value"]["write_iops"] == [0, 6.0]

    file_io = out["value"]["fileIO"]["/data/f.txt"]
    assert file_io["_total"]["timestamp"] == ["2026-09-08T10:00:00Z", "2026-09-08T10:00:05Z"]
    assert file_io["_total"]["rchar"] == [500, 530]
    assert file_io["1234"]["wchar"] == [500, 500]
    assert file_io["1234"]["rchar_speed"] == [4.0, 4.0]
    assert "syscr" not in file_io["1234"]
    assert out["value"]["fileMeta"]["/data/f.txt"] == {
        "mount_point": "/data", "fs_type": "lustre", "size": 4096,
    }
    assert out["value"]["processes"]["1234"]["source"] == ["alive", "alive"]


def test_new_io_transform_sets_iops_zero_when_counter_resets():
    t = NewIoTransform()
    acc = t.init()
    t.accumulate(acc, "2026-09-08T10:00:05Z", _new_io_record(1000, 2000, 90, 40), {})
    t.accumulate(acc, "2026-09-08T10:00:00Z", _new_io_record(1000, 2000, 100, 50), {})
    out = t.finalize(acc)
    assert out is not None
    assert out["value"]["read_iops"] == [0, 0]
    assert out["value"]["write_iops"] == [0, 0]


def test_io_latency_transform_copies_histograms_and_reverses():
    t = IoLatencyTransform()
    acc = t.init()
    read_hist = [2, 3]
    t.accumulate(acc, "2026-09-08T10:00:05Z", {"job_latency": {"read_hist": read_hist, "write_hist": [4, 5]}}, {})
    t.accumulate(acc, "2026-09-08T10:00:00Z", {"job_latency": {"read_hist": [0, 1], "write_hist": [1, 2]}}, {})
    read_hist.append(99)
    out = t.finalize(acc)
    assert out is not None
    assert out["timestamp"] == ["2026-09-08T10:00:00Z", "2026-09-08T10:00:05Z"]
    assert out["value"]["read_hist"] == [[0, 1], [2, 3]]
    assert out["value"]["write_hist"] == [[1, 2], [4, 5]]


def _fs_meta_record(total, rate, calls, errors):
    return {
        "job_metadata_ops_total": total,
        "job_metadata_ops_rate": rate,
        "job_ops": [{
            "op_id": 0, "op_name": "open", "calls": calls, "calls_rate": rate,
            "success": calls - errors, "errors": errors, "last_errno": 2,
            "total_latency_ns": 5_000_000, "max_latency_ns": 900_000,
            "latency_hist": [calls, errors],
        }],
        "processes": [{
            "pid": 1234, "metadata_ops_total": total // 2,
            "metadata_ops_rate": rate / 2,
            "ops": [{"op_name": "open", "errors": errors}],
        }],
    }


def test_fs_meta_transform_builds_ops_histograms_and_processes():
    t = FsMetaTransform()
    acc = t.init()
    t.accumulate(acc, "2026-09-08T10:00:05Z", _fs_meta_record(999, 42.5, 100, 2), {})
    t.accumulate(acc, "2026-09-08T10:00:00Z", _fs_meta_record(900, 40.0, 80, 1), {})
    out = t.finalize(acc)
    assert out is not None

    assert out["timestamp"] == ["2026-09-08T10:00:00Z", "2026-09-08T10:00:05Z"]
    assert out["value"]["ops_total"] == [900, 999]
    assert out["value"]["ops_rate"] == [40.0, 42.5]
    assert out["value"]["ops"]["open"]["calls"] == [80, 100]
    assert out["value"]["ops"]["open"]["avg_latency_us"] == [62.5, 50.0]
    assert out["value"]["ops"]["open"]["max_latency_us"] == [900.0, 900.0]
    assert out["value"]["latency_hist"]["open"] == [[80, 1], [100, 2]]
    assert out["value"]["processes"]["1234"]["timestamp"] == [
        "2026-09-08T10:00:00Z", "2026-09-08T10:00:05Z",
    ]
    assert out["value"]["processes"]["1234"]["errors"] == [1, 2]


# ---- 注册表派生 ----

def test_registry_derives_collectors_in_order():
    from backend.collectors.registry import COLLECTOR_REGISTRY
    assert list(COLLECTOR_REGISTRY.keys()) == [
        "cpumem", "net", "gpu", "new_io_usage", "fs_metadata",
    ]


def test_registry_collector_def_structure():
    from backend.collectors.registry import COLLECTOR_REGISTRY
    cpumem = COLLECTOR_REGISTRY["cpumem"]
    assert cpumem["trigger"] == "cpumem_collector"
    assert cpumem["metric"] == "cpu,mem"
    assert cpumem["section"] == "resources"
    keys = [o["key"] for o in cpumem["outputs"]]
    assert keys == ["job_cpu", "job_mem"]


def test_registry_views():
    from backend.collectors import registry
    assert registry.valid_sections() == {"resources", "fileio", "network", "gpu", "fsmetadata"}
    assert registry.section_metric_map()["resources"] == "cpu,mem"
    assert registry.section_metric_map()["fileio"] == "io_read_speed,io_write_speed"
    assert registry.section_metric_map()["fsmetadata"] == "fsmeta_ops_rate"
    network = registry.by_section("network")
    assert network is not None
    assert network["trigger"] == "net_collector"
    assert set(registry.section_output_keys("resources")) == {"job_cpu", "job_mem"}


def test_registry_transform_for_output():
    from backend.collectors import registry
    from backend.collectors.base import DirectTransform
    t = registry.transform_for("job_cpu")
    assert isinstance(t, DirectTransform)
