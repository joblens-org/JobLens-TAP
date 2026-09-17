"""签名游标绑定已授权查询；进程重启使临时签名密钥失效。"""

import base64
import hashlib
import hmac
import time
from typing import Final

from pydantic import BaseModel, ConfigDict, Field, ValidationError

MAX_TAP_CURSOR: Final = 64 * 1024
MAX_SEALED_CURSOR: Final = 96 * 1024


class CursorError(Exception):
    pass


class CursorPayload(BaseModel):
    model_config = ConfigDict(frozen=True, extra="forbid", strict=True)
    cursor: str = Field(max_length=MAX_TAP_CURSOR)
    scope: str
    expires: float


class CursorCodec:
    def __init__(self, secret: bytes, ttl: float = 300) -> None:
        self.secret = secret
        self.ttl = ttl

    def seal(self, cursor: str, scope: str) -> str:
        payload = (
            CursorPayload(cursor=cursor, scope=scope, expires=time.time() + self.ttl)
            .model_dump_json()
            .encode()
        )
        encoded = base64.urlsafe_b64encode(payload).decode()
        return (
            encoded + "." + hmac.new(self.secret, payload, hashlib.sha256).hexdigest()
        )

    def open(self, token: str, scope: str) -> str:
        if len(token) > MAX_SEALED_CURSOR:
            raise CursorError()
        try:
            encoded, signature = token.split(".")
            raw = base64.b64decode(encoded, altchars=b"-_", validate=True)
            expected = hmac.new(self.secret, raw, hashlib.sha256).hexdigest()
            if not hmac.compare_digest(signature, expected):
                raise CursorError()
            payload = CursorPayload.model_validate_json(raw)
        except (ValueError, ValidationError) as exc:
            raise CursorError() from exc
        if payload.scope != scope or payload.expires <= time.time():
            raise CursorError()
        return payload.cursor
