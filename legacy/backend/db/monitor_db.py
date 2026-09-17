"""
JobLens 监控记录 SQLite 数据库模块（独立版，无 FastINK 依赖）。

提供监控记录的增删查改功能，使用线程安全的连接池。
"""
import json
import logging
import os
import secrets
import sqlite3
import threading
from datetime import datetime, timedelta, timezone
from typing import Dict, List, Optional, Union

from ..config import get_db_path


logger = logging.getLogger(__name__)


class JobLensMonitorDB:
    """JobLens 监控记录 SQLite 数据库操作类。"""

    def __init__(self, db_path: Optional[str] = None):
        """
        初始化数据库连接。

        Args:
            db_path: 数据库文件路径，None 时从环境变量/默认值读取
        """
        if db_path is None:
            # 优先使用环境变量，其次使用配置文件，最后使用默认值
            env_db_path = os.environ.get('SQLITE_DB_PATH')
            if env_db_path:
                self.db_path = env_db_path
            else:
                self.db_path = get_db_path()
        else:
            self.db_path = db_path

        # 确保目录存在
        os.makedirs(os.path.dirname(self.db_path), exist_ok=True)

        # 线程本地存储用于连接复用
        self._local = threading.local()

        logger.info("Initializing database: path=%s", self.db_path)
        self._initialize_database()
        logger.info("Database initialized: path=%s", self.db_path)

    def _get_connection(self):
        """获取数据库连接（线程安全的连接复用）。"""
        # 检查线程本地存储中是否已有连接
        if not hasattr(self._local, 'conn'):
            # 创建新连接
            self._local.conn = sqlite3.connect(
                self.db_path,
                check_same_thread=False,  # 允许线程间共享连接
                timeout=10.0  # 查询超时时间
            )
            self._local.conn.row_factory = sqlite3.Row  # 返回字典格式的结果

            # 设置优化参数
            self._local.conn.execute("PRAGMA journal_mode=WAL")  # 写前日志，提高并发性能
            self._local.conn.execute("PRAGMA synchronous=NORMAL")  # 平衡性能和数据安全
            self._local.conn.execute("PRAGMA cache_size=-2000")  # 2MB 缓存

        return self._local.conn

    def close_connection(self):
        """关闭当前线程的数据库连接（用于清理）。"""
        if hasattr(self._local, 'conn'):
            self._local.conn.close()
            del self._local.conn

    def _initialize_database(self):
        """初始化数据库表结构（含自动迁移）。"""
        with self._get_connection() as conn:
            cursor = conn.cursor()
            cursor.execute('''
                CREATE TABLE IF NOT EXISTS job_monitor_records (
                    id INTEGER PRIMARY KEY AUTOINCREMENT,
                    owner TEXT NOT NULL,
                    jobId TEXT NOT NULL,
                    cluster_name TEXT,
                    nodeIp TEXT,
                    startTime TEXT,
                    monitorStartTime TEXT,
                    created_at TIMESTAMP DEFAULT (datetime('now', 'localtime'))
                )
            ''')

            # 自动迁移：检查旧表是否缺少 cluster_name 列
            cursor.execute("PRAGMA table_info(job_monitor_records)")
            columns = [row[1] for row in cursor.fetchall()]
            migrations_applied = 0
            if 'cluster_name' not in columns:
                cursor.execute('ALTER TABLE job_monitor_records ADD COLUMN cluster_name TEXT')
                migrations_applied += 1
            if 'user_groups' not in columns:
                cursor.execute('ALTER TABLE job_monitor_records ADD COLUMN user_groups TEXT DEFAULT ""')
                migrations_applied += 1

            # 创建索引
            cursor.execute('CREATE INDEX IF NOT EXISTS idx_username ON job_monitor_records(owner)')
            cursor.execute('CREATE INDEX IF NOT EXISTS idx_owner_jobid_cluster ON job_monitor_records(owner, jobId, cluster_name)')

            # 仪表盘配置表
            cursor.execute('''
                CREATE TABLE IF NOT EXISTS joblens_dashboards (
                    id INTEGER PRIMARY KEY AUTOINCREMENT,
                    uid TEXT NOT NULL UNIQUE,
                    title TEXT NOT NULL,
                    config TEXT NOT NULL,
                    owner TEXT NOT NULL DEFAULT '',
                    is_public INTEGER NOT NULL DEFAULT 0,
                    version INTEGER NOT NULL DEFAULT 1,
                    created_at TEXT DEFAULT (datetime('now', 'localtime')),
                    updated_at TEXT
                )
            ''')

            cursor.execute('''
                CREATE TABLE IF NOT EXISTS share_tokens (
                    id INTEGER PRIMARY KEY AUTOINCREMENT,
                    token TEXT NOT NULL UNIQUE,
                    cluster_name TEXT NOT NULL,
                    job_id TEXT NOT NULL,
                    user_groups TEXT NOT NULL DEFAULT '[]',
                    created_by TEXT NOT NULL DEFAULT '',
                    created_at TEXT NOT NULL,
                    expires_at TEXT NOT NULL,
                    revoked INTEGER NOT NULL DEFAULT 0,
                    access_count INTEGER NOT NULL DEFAULT 0,
                    last_accessed_at TEXT
                )
            ''')

            cursor.execute('''
                CREATE TABLE IF NOT EXISTS agent_tokens (
                    username TEXT PRIMARY KEY,
                    token TEXT NOT NULL UNIQUE,
                    user_groups TEXT NOT NULL DEFAULT '[]',
                    created_at TEXT NOT NULL,
                    expires_at TEXT NOT NULL,
                    revoked INTEGER NOT NULL DEFAULT 0,
                    last_used_at TEXT
                )
            ''')

            conn.commit()
            logger.debug("Database migrations applied: count=%s", migrations_applied)

    @staticmethod
    def _canonical_user_groups(user_groups: list[str]) -> str:
        return json.dumps(sorted(dict.fromkeys(user_groups)))

    @staticmethod
    def _utc_now_iso() -> str:
        return datetime.now(timezone.utc).isoformat()

    def add_record(self, record: Dict) -> int:
        """
        添加新的监视记录。

        Args:
            record: 包含记录信息的字典

        Returns:
            新记录的 ID

        Raises:
            ValueError: 缺少必填字段时抛出
        """
        required_fields = ['owner', 'jobId', 'nodeIp',
                           'startTime', 'monitorStartTime']

        # 验证必填字段
        for field in required_fields:
            if field not in record:
                logger.error("add_record validation failed: missing field=%s", field)
                raise ValueError(f"缺少必填字段: {field}")

        with self._get_connection() as conn:
            cursor = conn.cursor()
            cursor.execute('''
                INSERT INTO job_monitor_records (
                    owner, jobId, cluster_name, nodeIp,
                    startTime, monitorStartTime, user_groups
                ) VALUES (?, ?, ?, ?, ?, ?, ?)
            ''', (
                record['owner'],
                record['jobId'],
                record.get('cluster_name'),
                record['nodeIp'],
                record['startTime'],
                record['monitorStartTime'],
                record.get('user_groups', '')
            ))
            conn.commit()
            record_id = cursor.lastrowid
            logger.info("Record added: id=%s owner=%s jobId=%s cluster=%s",
                        record_id, record['owner'], record['jobId'],
                        record.get('cluster_name', 'N/A'))
            return record_id

    def get_record_by_username_and_job_id(
        self,
        owner: str,
        jobId: str,
        cluster_name: Optional[str] = None,
        user_groups: Optional[str] = None,
    ) -> Optional[Dict]:
        """
        根据用户名和作业 ID 获取记录。

        Args:
            owner: 用户名
            jobId: 作业 ID
            cluster_name: 集群名称（可选，传入则按集群过滤）
            user_groups: 用户组（逗号分隔字符串，可选，传入则按用户组过滤）

        Returns:
            记录字典或 None
        """
        with self._get_connection() as conn:
            cursor = conn.cursor()
            if cluster_name is not None and user_groups is not None:
                cursor.execute(
                    'SELECT * FROM job_monitor_records WHERE owner = ? AND jobId = ? AND cluster_name = ? AND user_groups = ?',
                    (owner, jobId, cluster_name, user_groups)
                )
            elif cluster_name is not None:
                cursor.execute(
                    'SELECT * FROM job_monitor_records WHERE owner = ? AND jobId = ? AND cluster_name = ?',
                    (owner, jobId, cluster_name)
                )
            elif user_groups is not None:
                cursor.execute(
                    'SELECT * FROM job_monitor_records WHERE owner = ? AND jobId = ? AND user_groups = ?',
                    (owner, jobId, user_groups)
                )
            else:
                cursor.execute(
                    'SELECT * FROM job_monitor_records WHERE owner = ? AND jobId = ?',
                    (owner, jobId)
                )
            row = cursor.fetchone()
            result = dict(row) if row else None
            logger.debug("get_record_by_username_and_job_id: owner=%s jobId=%s found=%s",
                         owner, jobId, result is not None)
            return result

    def get_user_records(
        self,
        owner: str,
        user_groups: Optional[str] = None,
        limit: int = 100,
    ) -> List[Dict]:
        """
        获取指定用户的所有记录。

        Args:
            owner: 用户名
            user_groups: 用户组（逗号分隔字符串，可选，传入则按用户组过滤）
            limit: 返回记录数量限制

        Returns:
            记录列表
        """
        with self._get_connection() as conn:
            cursor = conn.cursor()
            if user_groups is not None:
                cursor.execute('''
                    SELECT * FROM job_monitor_records
                    WHERE owner = ? AND user_groups = ?
                    ORDER BY monitorStartTime DESC
                ''', (owner, user_groups))
            else:
                cursor.execute('''
                    SELECT * FROM job_monitor_records
                    WHERE owner = ?
                    ORDER BY monitorStartTime DESC
                ''', (owner,))
            rows = cursor.fetchall()
            logger.debug("get_user_records: owner=%s count=%s", owner, len(rows))
            return [dict(row) for row in rows]

    def get_record_by_id(self, record_id: int) -> Optional[Dict]:
        """
        根据 ID 获取记录。

        Args:
            record_id: 记录 ID

        Returns:
            记录字典或 None
        """
        with self._get_connection() as conn:
            cursor = conn.cursor()
            cursor.execute('SELECT * FROM job_monitor_records WHERE id = ?', (record_id,))
            row = cursor.fetchone()
            result = dict(row) if row else None
            logger.debug("get_record_by_id: record_id=%s found=%s", record_id, result is not None)
            return result

    def get_record_by_job_id(
        self,
        jobId: str,
        owner: Optional[str] = None,
        cluster_name: Optional[str] = None,
        user_groups: Optional[str] = None,
    ) -> Optional[Dict]:
        """
        根据作业 ID 获取记录。

        Args:
            jobId: 作业 ID
            owner: 作业所有者（传入则按 owner 过滤，防止跨用户枚举他人监控记录）
            cluster_name: 集群名称（可选，传入则按集群过滤）
            user_groups: 用户组（逗号分隔字符串，可选，传入则按用户组过滤）

        Returns:
            记录字典或 None
        """
        with self._get_connection() as conn:
            cursor = conn.cursor()
            conditions = ["jobId = ?"]
            params: list[str] = [jobId]
            if owner is not None:
                conditions.append("owner = ?")
                params.append(owner)
            if cluster_name is not None:
                conditions.append("cluster_name = ?")
                params.append(cluster_name)
            if user_groups is not None:
                conditions.append("user_groups = ?")
                params.append(user_groups)
            where = " AND ".join(conditions)
            cursor.execute(
                f"SELECT * FROM job_monitor_records WHERE {where}",
                params,
            )
            row = cursor.fetchone()
            result = dict(row) if row else None
            logger.debug("get_record_by_job_id: jobId=%s owner=%s cluster=%s found=%s",
                         jobId, owner, cluster_name, result is not None)
            return result

    def get_all_records(self, limit: int = 1000) -> List[Dict]:
        """
        获取所有记录。

        Args:
            limit: 返回记录数量限制

        Returns:
            记录列表
        """
        with self._get_connection() as conn:
            cursor = conn.cursor()
            cursor.execute('''
                SELECT * FROM job_monitor_records
                ORDER BY monitorStartTime DESC
                LIMIT ?
            ''', (limit,))
            rows = cursor.fetchall()
            logger.debug("get_all_records: limit=%s count=%s", limit, len(rows))
            return [dict(row) for row in rows]

    def create_share_token(
        self,
        cluster_name: str,
        job_id: str,
        user_groups: list[str],
        created_by: str,
        ttl_hours: int,
    ) -> Dict[str, Optional[Union[str, int]]]:
        canonical_groups = self._canonical_user_groups(user_groups)
        now = datetime.now(timezone.utc)
        now_iso = now.isoformat()
        expires_at = (now + timedelta(hours=ttl_hours)).isoformat()

        with self._get_connection() as conn:
            cursor = conn.cursor()
            cursor.execute('''
                SELECT * FROM share_tokens
                WHERE cluster_name = ? AND job_id = ? AND user_groups = ?
                    AND created_by = ? AND revoked = 0 AND expires_at > ?
                ORDER BY id ASC
                LIMIT 1
            ''', (cluster_name, job_id, canonical_groups, created_by, now_iso))
            existing = cursor.fetchone()
            if existing:
                return dict(existing)

            token = secrets.token_urlsafe(32)
            cursor.execute('''
                INSERT INTO share_tokens (
                    token, cluster_name, job_id, user_groups,
                    created_by, created_at, expires_at
                ) VALUES (?, ?, ?, ?, ?, ?, ?)
            ''', (
                token,
                cluster_name,
                job_id,
                canonical_groups,
                created_by,
                now_iso,
                expires_at,
            ))
            conn.commit()
            cursor.execute('SELECT * FROM share_tokens WHERE token = ?', (token,))
            row = cursor.fetchone()
            return dict(row) if row else {}

    def get_share_token_by_token(self, token: str) -> Optional[Dict[str, Optional[Union[str, int]]]]:
        with self._get_connection() as conn:
            cursor = conn.cursor()
            cursor.execute('SELECT * FROM share_tokens WHERE token = ?', (token,))
            row = cursor.fetchone()
            return dict(row) if row else None

    def touch_share_token(self, token: str) -> None:
        with self._get_connection() as conn:
            cursor = conn.cursor()
            cursor.execute('''
                UPDATE share_tokens
                SET access_count = access_count + 1, last_accessed_at = ?
                WHERE token = ?
            ''', (self._utc_now_iso(), token))
            conn.commit()

    def upsert_agent_token(
        self,
        username: str,
        user_groups: list[str],
        ttl_hours: int,
    ) -> Dict[str, Optional[Union[str, int]]]:
        canonical_groups = self._canonical_user_groups(user_groups)
        now = datetime.now(timezone.utc)
        now_iso = now.isoformat()
        expires_at = (now + timedelta(hours=ttl_hours)).isoformat()
        token = secrets.token_urlsafe(32)

        with self._get_connection() as conn:
            cursor = conn.cursor()
            cursor.execute('SELECT * FROM agent_tokens WHERE username = ?', (username,))
            existing = cursor.fetchone()
            if existing:
                cursor.execute('''
                    UPDATE agent_tokens
                    SET token = ?, user_groups = ?, created_at = ?,
                        expires_at = ?, revoked = 0
                    WHERE username = ?
                ''', (token, canonical_groups, now_iso, expires_at, username))
            else:
                cursor.execute('''
                    INSERT INTO agent_tokens (
                        username, token, user_groups, created_at, expires_at
                    ) VALUES (?, ?, ?, ?, ?)
                ''', (username, token, canonical_groups, now_iso, expires_at))
            conn.commit()
            cursor.execute('SELECT * FROM agent_tokens WHERE username = ?', (username,))
            row = cursor.fetchone()
            return dict(row) if row else {}

    def get_agent_token(self, username: str) -> Optional[Dict[str, Optional[Union[str, int]]]]:
        with self._get_connection() as conn:
            cursor = conn.cursor()
            cursor.execute('SELECT * FROM agent_tokens WHERE username = ?', (username,))
            row = cursor.fetchone()
            return dict(row) if row else None

    def get_agent_token_by_token(self, token: str) -> Optional[Dict[str, Optional[Union[str, int]]]]:
        with self._get_connection() as conn:
            cursor = conn.cursor()
            cursor.execute('SELECT * FROM agent_tokens WHERE token = ?', (token,))
            row = cursor.fetchone()
            return dict(row) if row else None

    def touch_agent_token(self, token: str) -> None:
        with self._get_connection() as conn:
            cursor = conn.cursor()
            cursor.execute(
                'UPDATE agent_tokens SET last_used_at = ? WHERE token = ?',
                (self._utc_now_iso(), token),
            )
            conn.commit()

    def revoke_agent_token(self, username: str) -> None:
        with self._get_connection() as conn:
            cursor = conn.cursor()
            cursor.execute('UPDATE agent_tokens SET revoked = 1 WHERE username = ?', (username,))
            conn.commit()

    def get_dashboard(self, uid: str) -> Optional[Dict]:
        with self._get_connection() as conn:
            cursor = conn.cursor()
            cursor.execute(
                'SELECT * FROM joblens_dashboards WHERE uid = ?',
                (uid,)
            )
            row = cursor.fetchone()
            result = dict(row) if row else None
            logger.debug("get_dashboard: uid=%s found=%s", uid, result is not None)
            return result

    def upsert_dashboard(self, uid: str, title: str, config: str, owner: str) -> Dict:
        with self._get_connection() as conn:
            cursor = conn.cursor()
            cursor.execute(
                'SELECT * FROM joblens_dashboards WHERE uid = ?',
                (uid,)
            )
            existing = cursor.fetchone()
            if existing:
                cursor.execute('''
                    UPDATE joblens_dashboards
                    SET title = ?, config = ?, owner = ?,
                        version = version + 1,
                        updated_at = datetime('now', 'localtime')
                    WHERE uid = ?
                ''', (title, config, owner, uid))
                conn.commit()
                logger.info("Dashboard updated: uid=%s version=%s",
                            uid, existing['version'] + 1)
            else:
                cursor.execute('''
                    INSERT INTO joblens_dashboards (uid, title, config, owner)
                    VALUES (?, ?, ?, ?)
                ''', (uid, title, config, owner))
                conn.commit()
                logger.info("Dashboard created: uid=%s", uid)
            cursor.execute(
                'SELECT * FROM joblens_dashboards WHERE uid = ?',
                (uid,)
            )
            row = cursor.fetchone()
            return dict(row) if row else {}

    def delete_dashboard(self, uid: str) -> bool:
        with self._get_connection() as conn:
            cursor = conn.cursor()
            cursor.execute(
                'DELETE FROM joblens_dashboards WHERE uid = ?',
                (uid,)
            )
            conn.commit()
            deleted = cursor.rowcount > 0
            logger.info("Dashboard deleted: uid=%s success=%s", uid, deleted)
            return deleted

    def list_dashboards(self, owner: Optional[str] = None) -> List[Dict]:
        with self._get_connection() as conn:
            cursor = conn.cursor()
            if owner is not None:
                cursor.execute(
                    'SELECT * FROM joblens_dashboards WHERE owner = ? ORDER BY updated_at DESC',
                    (owner,)
                )
            else:
                cursor.execute(
                    'SELECT * FROM joblens_dashboards ORDER BY updated_at DESC'
                )
            rows = cursor.fetchall()
            logger.debug("list_dashboards: owner=%s count=%s", owner, len(rows))
            return [dict(row) for row in rows]
