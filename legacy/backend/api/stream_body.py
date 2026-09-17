"""续传请求体边界：先限流读取，再解析，拒绝多来源游标。"""
import json
from typing import Final

import anyio
from fastapi import HTTPException, Request
from pydantic import BaseModel, ConfigDict, Field, JsonValue, ValidationError

from ..tap.stream_cursor import MAX_SEALED_CURSOR

MAX_RESUME_BODY: Final = 128 * 1024


class DuplicateBodyKeyError(Exception):
    def __init__(self, key: str) -> None:
        self.key = key
        super().__init__(key)


def unique_body_pairs(pairs: list[tuple[str, JsonValue]]) -> dict[str, JsonValue]:
    fields: dict[str, JsonValue] = {}
    for key, value in pairs:
        if key in fields:
            raise DuplicateBodyKeyError(key)
        fields[key] = value
    return fields


class ResumeBody(BaseModel):
    model_config = ConfigDict(frozen=True, extra="forbid", strict=True)
    cursor: str = Field(min_length=1, max_length=MAX_SEALED_CURSOR)


async def continuation_cursor(request: Request) -> str | None:
    if request.method != "POST":
        if len(request.query_params.getlist("cursor")) > 1:
            raise HTTPException(400, "duplicate cursor")
        return request.query_params.get("cursor")
    if "cursor" in request.query_params or "last-event-id" in request.headers:
        raise HTTPException(400, "POST cursor must only appear in the JSON body")
    if request.headers.get("content-type", "").split(";")[0].strip().lower() != "application/json" or request.headers.get("content-encoding"):
        raise HTTPException(415, "uncompressed application/json required")
    body = bytearray()
    try:
        with anyio.fail_after(10):
            async for chunk in request.stream():
                if len(body) + len(chunk) > MAX_RESUME_BODY:
                    raise HTTPException(413, "continuation body too large")
                body.extend(chunk)
        return ResumeBody.model_validate(json.loads(body, object_pairs_hook=unique_body_pairs)).cursor
    except TimeoutError as exc:
        raise HTTPException(408, "continuation body timeout") from exc
    except (ValidationError, json.JSONDecodeError, UnicodeDecodeError, DuplicateBodyKeyError) as exc:
        raise HTTPException(400, "invalid continuation body") from exc
