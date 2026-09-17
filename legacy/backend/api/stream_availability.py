import anyio
import httpx
from fastapi import APIRouter, HTTPException, Request
from pydantic import JsonValue, ValidationError

from ..clusters import resolver
from ..db.engine import get_db
from ..share.service import is_token_valid
from ..tap.stream_budget import AdmissionError, QueryIdentity
from ..tap.collector_selection import CURRENT_COLLECTORS
from ..tap.presence import PresenceEnvelope, PresenceError
from .relay import _parse_user_groups

router = APIRouter()


@router.get("/share/{token}/availability")
async def availability(token: str, request: Request) -> dict[str, JsonValue]:
    row = await anyio.to_thread.run_sync(get_db().get_share_token_by_token, token)
    if row is None:
        raise HTTPException(404, "share token not found")
    if not is_token_valid(row):
        raise HTTPException(410, "share token expired or revoked")
    name = str(row["cluster_name"])
    config = await anyio.to_thread.run_sync(resolver.get_cluster_config, name)
    tags = await anyio.to_thread.run_sync(
        resolver.resolve_tags, config, _parse_user_groups(row.get("user_groups"))
    )
    if not tags:
        raise HTTPException(403, "no authorized tags")
    client = request.app.state.tap_stream
    identity = QueryIdentity(
        str(row.get("created_by") or "share"),
        ",".join(f"{name}:{tag}" for tag in tags),
        "agent",
    )
    count = 0
    clusters = [name] if config.type == "slurm" else [f"{name}:{tag}" for tag in dict.fromkeys(tags)]
    try:
        with client.admission.enter(identity), anyio.fail_after(20):
            for cluster, collector in ((cluster, collector) for cluster in clusters for collector in CURRENT_COLLECTORS):
                async with client.client.stream(
                    "GET",
                    "/data/raw",
                    params={
                        "cluster": cluster, "collector": collector,
                        "job": str(row["job_id"]), "size": "1",
                        "full_range": "true", "flatten": "false", "fields": "data.job_id",
                    },
                ) as response:
                    response.raise_for_status()
                    raw = bytearray()
                    async for chunk in response.aiter_bytes():
                        if len(raw) + len(chunk) > 65536:
                            raise HTTPException(502, "availability response budget")
                        raw.extend(chunk)
                    parsed = PresenceEnvelope.model_validate_json(raw)
                    count += parsed.count_for(collector)
    except AdmissionError as exc:
        raise HTTPException(429, "busy", headers={"Retry-After": "2"}) from exc
    except (httpx.HTTPError, TimeoutError, ValidationError, PresenceError) as exc:
        raise HTTPException(502, "availability upstream failed") from exc
    return {
        "exists": count > 0,
        "count": count,
        "job_id": str(row["job_id"]),
        "cluster_name": name,
    }
