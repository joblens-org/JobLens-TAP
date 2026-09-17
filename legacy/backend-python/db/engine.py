"""进程内 DB 单例。

替代 9 处散落的 JobLensMonitorDB() 实例化（每次都跑建表/迁移）。
路径在首次 get_db() 调用时解析（尊重 SQLITE_DB_PATH 运行时覆盖，供测试隔离），
reset_db() 供测试在切换 DB 路径后强制重建实例。

底层复用现有 JobLensMonitorDB 实现（含建表/迁移/线程本地连接），
Phase 1 不改其 SQL 语义，仅改「如何获取实例」。
"""
from __future__ import annotations

import threading

from .monitor_db import JobLensMonitorDB

_instance: JobLensMonitorDB | None = None
_lock = threading.Lock()


def get_db() -> JobLensMonitorDB:
    """获取进程内 DB 单例（首次调用时按当前环境变量解析路径并建表）。"""
    global _instance
    if _instance is None:
        with _lock:
            if _instance is None:
                _instance = JobLensMonitorDB()
    return _instance


def reset_db() -> None:
    """重置单例（测试用：切换 SQLITE_DB_PATH 后需重建实例）。"""
    global _instance
    with _lock:
        if _instance is not None:
            try:
                _instance.close_connection()
            except Exception:
                pass
        _instance = None
