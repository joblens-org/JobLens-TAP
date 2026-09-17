"""TAP NDJSON 边界：限制单行字节，完整解析后才交付消费者。"""
from collections.abc import AsyncIterable, AsyncIterator
from typing import Annotated, Literal, assert_never

from pydantic import BaseModel, ConfigDict, Field, JsonValue, TypeAdapter, ValidationError


class StreamProtocolError(Exception):
    def __init__(self, kind: str) -> None:
        self.kind = kind
        super().__init__(kind)


class FrozenModel(BaseModel):
    model_config = ConfigDict(frozen=True, extra="allow", strict=True)


class RecordsData(FrozenModel):
    records: list[dict[str, JsonValue]]
    returned: int = Field(ge=0)


class DoneData(FrozenModel):
    complete: bool
    truncated: bool
    stop_reason: str
    returned: int = Field(ge=0)
    cursor: str = ""
    failed_clusters: list[str] = Field(default_factory=list)


class ErrorData(FrozenModel):
    kind: str
    message: str


class Meta(FrozenModel):
    type: Literal["meta"]
    data: dict[str, JsonValue]


class Records(FrozenModel):
    type: Literal["records"]
    data: RecordsData


class Done(FrozenModel):
    type: Literal["done"]
    data: DoneData


class Error(FrozenModel):
    type: Literal["error"]
    data: ErrorData


class Ping(FrozenModel):
    type: Literal["ping"]
    data: JsonValue = None


Message = Annotated[Meta | Records | Done | Error | Ping, Field(discriminator="type")]
ADAPTER = TypeAdapter(Message)


async def parse_messages(chunks: AsyncIterable[bytes], max_line: int) -> AsyncIterator[Message]:
    buffer = bytearray()
    async for chunk in chunks:
        for piece_index, piece in enumerate(chunk.split(b"\n")):
            if piece_index:
                if buffer.strip():
                    try:
                        yield ADAPTER.validate_json(buffer)
                    except ValidationError as exc:
                        raise StreamProtocolError("invalid_message") from exc
                buffer.clear()
            if len(buffer) + len(piece) > max_line:
                raise StreamProtocolError("line_budget")
            buffer.extend(piece)
    if buffer.strip():
        raise StreamProtocolError("unterminated_line")


def encode(message: Message) -> bytes:
    match message:
        case Meta() | Records() | Done() | Error() | Ping():
            return (message.model_dump_json() + "\n").encode()
        case unreachable:
            assert_never(unreachable)
