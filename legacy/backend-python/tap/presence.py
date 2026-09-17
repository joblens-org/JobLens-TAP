from typing import ClassVar

from pydantic import BaseModel, ConfigDict, Field


class PresencePagination(BaseModel):
    model_config: ClassVar[ConfigDict] = ConfigDict(frozen=True, strict=True)
    total: int = Field(default=0, ge=0)
    returned: int = Field(default=0, ge=0)
    has_more: bool = False


class PresenceRecord(BaseModel):
    model_config: ClassVar[ConfigDict] = ConfigDict(frozen=True, strict=True)
    collector: str


class PresenceData(BaseModel):
    model_config: ClassVar[ConfigDict] = ConfigDict(frozen=True, strict=True)
    records: list[PresenceRecord] = Field(max_length=1)
    pagination: PresencePagination


class PresenceError(ValueError):
    def __init__(self, collector: str) -> None:
        self.collector: str = collector
        super().__init__("invalid collector presence response")


class PresenceEnvelope(BaseModel):
    model_config: ClassVar[ConfigDict] = ConfigDict(frozen=True, strict=True)
    code: int
    data: PresenceData

    def count_for(self, collector: str) -> int:
        pagination = self.data.pagination
        total = pagination.total
        supplied = pagination.model_fields_set
        # Go 省略零 total 时，必须由完整空页信息佐证，不能推断非空计数。
        if "total" not in supplied and not {"returned", "has_more"} <= supplied:
            raise PresenceError(collector)
        if (self.code != 0
                or any(record.collector != collector for record in self.data.records)
                or ("returned" in supplied and pagination.returned != len(self.data.records))
                or (pagination.has_more and not self.data.records)
                or bool(total) != bool(self.data.records)):
            raise PresenceError(collector)
        return total
