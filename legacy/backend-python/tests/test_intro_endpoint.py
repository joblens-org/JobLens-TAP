from __future__ import annotations

import copy
from typing import ClassVar

from fastapi.testclient import TestClient
from pydantic import BaseModel, ConfigDict

from backend.app.main import app
from backend.share.intro import DATA_INTRO, DATA_INTRO_VERSION, intro_version


class LocaleIntroPayload(BaseModel):
    model_config: ClassVar[ConfigDict] = ConfigDict(frozen=True)

    intro: str
    fields: dict[str, str]
    collection: str
    api_usage: str
    polling: str


class EndpointPayload(BaseModel):
    model_config: ClassVar[ConfigDict] = ConfigDict(frozen=True)

    method: str
    path: str
    params: list[str]


class DataIntroPayload(BaseModel):
    model_config: ClassVar[ConfigDict] = ConfigDict(frozen=True)

    zh: LocaleIntroPayload
    en: LocaleIntroPayload
    endpoints: list[EndpointPayload]


def test_data_intro_endpoint_returns_public_static_contract() -> None:
    client = TestClient(app)

    response = client.get("/api/v2/docs/data-intro")

    assert response.status_code == 200
    assert response.headers["cache-control"] == "public, max-age=3600"

    payload = DataIntroPayload.model_validate_json(response.text)
    assert payload.model_fields_set == {"zh", "en", "endpoints"}

    expected_fields = {
        "cpu": "data.summary.cpuPercent",
        "mem": "data.summary.mem_rss_kb",
        "io_bytes": "data.job_total.rchar",
        "metadata_ops": "data.job_metadata_ops_rate",
    }
    for section in (payload.zh, payload.en):
        assert section.model_fields_set == {"intro", "fields", "collection", "api_usage", "polling"}
        assert section.fields == expected_fields

    assert [endpoint.model_dump() for endpoint in payload.endpoints] == [
        {"method": "GET", "path": "/api/v2/share/{token}/stream", "params": ["token", "from", "to", "collector", "fields", "max_records", "cursor"]},
        {"method": "GET", "path": "/api/v2/share/{token}/availability", "params": ["token"]},
        {"method": "GET", "path": "/api/v2/share/{token}", "params": ["token"]},
        {"method": "POST", "path": "/api/v2/agent/{token}/collect", "params": ["token"]},
        {"method": "POST", "path": "/api/v2/agent/{token}/share", "params": ["token"]},
        {"method": "GET", "path": "/api/v2/docs/data-intro", "params": []},
        {"method": "GET", "path": "/api/v2/docs/data-intro/version", "params": []},
    ]


def test_data_intro_supports_etag_revalidation() -> None:
    client = TestClient(app)

    first = client.get("/api/v2/docs/data-intro")
    assert first.status_code == 200
    etag = first.headers["etag"]
    assert etag == f'"{DATA_INTRO_VERSION}"'

    revalidated = client.get("/api/v2/docs/data-intro", headers={"If-None-Match": etag})
    assert revalidated.status_code == 304

    mismatched = client.get("/api/v2/docs/data-intro", headers={"If-None-Match": '"stale"'})
    assert mismatched.status_code == 200


def test_version_endpoint_returns_content_hash_probe() -> None:
    client = TestClient(app)

    response = client.get("/api/v2/docs/data-intro/version")
    assert response.status_code == 200
    assert response.json() == {"document": "data-intro", "version": DATA_INTRO_VERSION}
    assert response.headers["cache-control"] == "no-cache"
    assert response.headers["etag"] == f'"{DATA_INTRO_VERSION}"'

    revalidated = client.get(
        "/api/v2/docs/data-intro/version",
        headers={"If-None-Match": response.headers["etag"]},
    )
    assert revalidated.status_code == 304


def test_intro_version_only_changes_with_content() -> None:
    assert DATA_INTRO_VERSION == intro_version(DATA_INTRO)
    assert len(DATA_INTRO_VERSION) == 16

    mutated = copy.deepcopy(DATA_INTRO)
    mutated["zh"]["intro"] = mutated["zh"]["intro"] + "x"
    assert intro_version(mutated) != DATA_INTRO_VERSION

    same_content = copy.deepcopy(DATA_INTRO)
    assert intro_version(same_content) == DATA_INTRO_VERSION
