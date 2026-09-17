from datetime import datetime, timezone

from ..collectors.registry import COLLECTOR_REGISTRY
from ..tap.stream_config import StreamSettings
from .stream_detail import instant
from .detail_fields import FIELDS, SelectionError


def raw_parameters(outputs: dict[str, str], window: tuple[str, str], since: str | None) -> dict[str, str]:
    settings = StreamSettings()
    if not outputs or outputs.keys() - FIELDS.keys():
        raise SelectionError(tuple(outputs))
    start, end = window
    lower = max(instant(start), instant(since) - settings.lookback_seconds) if since else instant(start)
    collectors = [name for name, definition in COLLECTOR_REGISTRY.items() if any(out["key"] in outputs for out in definition["outputs"])]
    fields = {"data." + field for output in outputs for field in FIELDS[output]}
    return {"from": datetime.fromtimestamp(lower, timezone.utc).isoformat(), "to": datetime.fromtimestamp(instant(end), timezone.utc).isoformat(), "collector": ",".join(collectors), "fields": ",".join(sorted(fields)), "max_records": str(settings.detail_records)}
