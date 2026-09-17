from typing import Final

from ..collectors.registry import COLLECTOR_REGISTRY

CURRENT_COLLECTORS: Final = tuple(COLLECTOR_REGISTRY)


class CollectorSelectionError(ValueError):
    def __init__(self, collector: str) -> None:
        self.collector = collector
        super().__init__("collector io is deprecated; use new_io_usage" if collector == "io" else "unknown collector")


def selected_collectors(value: str | None) -> tuple[str, ...]:
    if not value:
        return CURRENT_COLLECTORS
    names = tuple(dict.fromkeys(part.strip() for part in value.split(",")))
    for name in names:
        if name not in CURRENT_COLLECTORS:
            raise CollectorSelectionError(name)
    return names
