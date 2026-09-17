"""按已解析的授权路由聚合完整样本时间范围，不使用查询窗口或当前时间。"""

import logging
from datetime import datetime, timezone
from typing import ClassVar, TypedDict

from pydantic import AwareDatetime, BaseModel, ConfigDict, Field, ValidationError
from requests import RequestException

from .client import tap_check_job

logger = logging.getLogger(__name__)


class SampleRange(BaseModel):
    model_config: ClassVar[ConfigDict] = ConfigDict(frozen=True)
    first_seen: AwareDatetime
    last_seen: AwareDatetime


class SampleData(BaseModel):
    model_config: ClassVar[ConfigDict] = ConfigDict(frozen=True)
    exists: bool = Field(strict=True)
    time: SampleRange | None = None


class SampleEnvelope(BaseModel):
    model_config: ClassVar[ConfigDict] = ConfigDict(frozen=True)
    code: int = Field(strict=True)
    data: SampleData


class MonitoringTime(TypedDict, total=False):
    first_seen: str
    last_seen: str
    duration_sec: float


def monitoring_time(cluster: str, job: str, tags: list[str | None]) -> MonitoringTime:
    """复用 TAP 的全采集器 size=0 聚合；任一路由不完整就不提供时间。"""
    starts: list[datetime] = []
    ends: list[datetime] = []
    try:
        for tag in dict.fromkeys(tags):
            response = SampleEnvelope.model_validate(tap_check_job(cluster, job, tag))
            if response.code != 0:
                return {}
            if not response.data.exists:
                continue
            span = response.data.time
            if span is None or span.last_seen < span.first_seen:
                return {}
            starts.append(span.first_seen)
            ends.append(span.last_seen)
    except (RequestException, ValidationError):
        logger.warning("TAP monitoring time unavailable: cluster=%s job=%s", cluster, job)
        return {}
    if not starts:
        return {}
    first, last = min(starts), max(ends)
    return {
        "first_seen": first.astimezone(timezone.utc).isoformat(),
        "last_seen": last.astimezone(timezone.utc).isoformat(),
        "duration_sec": (last - first).total_seconds(),
    }
