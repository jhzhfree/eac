"""Registered read-only Git and HTTPS capabilities. No client-supplied paths or URLs."""

import hashlib
import json
import os
import re
import sqlite3
import ssl
import subprocess
from pathlib import Path
from uuid import UUID

import httpx
from cryptography.fernet import Fernet, InvalidToken
from fastapi import FastAPI, Header, HTTPException, Response

app = FastAPI(docs_url=None, redoc_url=None, openapi_url=None)
config = json.loads(Path(os.environ["EDWP_BROKER_POLICY"]).read_text())


def post(port, path, data, secret):
    result = httpx.post(
        f"http://127.0.0.1:{port}/{path}",
        headers={"Authorization": "Bearer " + secret},
        json=data,
        timeout=5,
        trust_env=False,
    )
    result.raise_for_status()
    return result.json()


def inspect_repo(rule):
    # No checkout, hooks, filters or repository-supplied commands.
    def git(*args):
        return subprocess.check_output(
            ["git", "-C", rule["path"], *args],
            timeout=8,
            stderr=subprocess.DEVNULL,
            env={
                "PATH": os.environ["PATH"],
                "GIT_CONFIG_NOSYSTEM": "1",
                "GIT_NO_LAZY_FETCH": "1",
            },
        )

    sha = git("rev-parse", "--verify", "HEAD^{commit}").decode().strip()
    files = [f.lower() for f in git("ls-tree", "-rz", "--name-only", sha).split(b"\0") if f]
    return {
        "commit": sha,
        "files": len(files),
        "tests": sum(b"test" in f.split(b"/")[-1] for f in files),
        "workflows": sum(f.startswith(b".github/workflows/") for f in files),
        "readme": b"readme.md" in files,
    }


def model(summary, rule, context):
    # Explicit low-sensitivity opt-in, fixed profile and bounded single request. Never retry a lost reply.
    if rule.get("profile") != "public-summary":
        return
    if rule.get("classification") != "PUBLIC":
        raise ValueError
    gateway = config["gateway"]
    if not gateway["url"].startswith(("https://", "http://127.0.0.1:")):
        raise ValueError
    secret = (
        Fernet(Path(gateway["unseal_file"]).read_bytes())
        .decrypt(Path(gateway["sealed_file"]).read_bytes())
        .decode("ascii")
    )
    result = httpx.post(
        gateway["url"].rstrip("/") + "/v1/chat/completions",
        timeout=12,
        trust_env=False,
        headers={
            "Authorization": "Bearer " + secret,
            "X-EDWP-Run": context["run_id"],
            "X-EDWP-Budget": context["budget_ref"],
        },
        json={
            "model": gateway["model"],
            "max_tokens": 8 if gateway["model"] == "mock-text" else 128,
            "stream": True,
            "messages": [
                {
                    "role": "user",
                    "content": "根据以下仓库计数给出一句质量改进建议 "
                    + json.dumps({k: v for k, v in summary.items() if k != "commit"}),
                }
            ],
        },
    )
    result.raise_for_status()
    parts = []
    usage = None
    for line in result.iter_lines():
        if not line.startswith("data:"):
            continue
        data = line[5:].strip()
        if data == "[DONE]":
            text = "".join(parts)
            if not text or secret in text:
                raise ValueError
            if type(usage) is not int or usage < 0 or not result.headers.get("X-Request-ID"):
                raise ValueError("missing usage receipt")
            summary["model_request"] = result.headers["X-Request-ID"]
            summary["budget"] = context["budget_ref"]
            summary["tokens"] = usage
            summary["advice"] = text[:500]
            return
        chunk = json.loads(data)
        if "error" in chunk:
            raise ValueError
        if chunk.get("usage"):
            usage = chunk["usage"]["total_tokens"]
        for choice in chunk["choices"]:
            parts.append(choice["delta"].get("content") or "")
    raise ValueError("incomplete model response")


@app.post("/v1/repository.read")
def read(body: dict, authorization: str = Header(default="")):
    return invoke(body, authorization, "API")


@app.post("/mcp")
def mcp(
    body: dict, authorization: str = Header(default=""), origin: str | None = Header(default=None)
):
    """Stateless JSON responses for the pilot worker's MCP tools client."""
    if origin is not None or not authorization.startswith("Bearer "):
        raise HTTPException(403, "local clients only")
    request_id = body.get("id")

    def error(code, message):
        return {"jsonrpc": "2.0", "id": request_id, "error": {"code": code, "message": message}}

    if body.get("jsonrpc") != "2.0":
        return error(-32600, "Invalid Request")
    method = body.get("method")
    if method == "notifications/initialized" and "id" not in body:
        return Response(status_code=202)
    if type(request_id) not in (str, int):
        return error(-32600, "Invalid Request")
    params = body.get("params", {})
    if method == "initialize":
        result = {
            "protocolVersion": "2025-06-18",
            "capabilities": {"tools": {}},
            "serverInfo": {"name": "edwp-eac", "version": "1.0"},
        }
    elif method == "tools/list":
        result = {
            "tools": [
                {
                    "name": "repository.read",
                    "description": "Read the assigned repository summary",
                    "inputSchema": {
                        "type": "object",
                        "properties": {"resource": {"type": "string"}},
                        "required": ["resource"],
                        "additionalProperties": False,
                    },
                    "annotations": {"readOnlyHint": True},
                }
            ]
        }
    elif method == "tools/call":
        if (
            not isinstance(params, dict)
            or params.get("name") != "repository.read"
            or set(params) != {"name", "arguments", "_meta"}
        ):
            return error(-32602, "Invalid tool parameters")
        meta = params["_meta"]
        context = meta.get("edwp/context") if isinstance(meta, dict) else None
        if not isinstance(context, dict) or params["arguments"] != {
            "resource": context.get("resource")
        }:
            return error(-32602, "Invalid resource mapping")
        bundle = invoke({"context": context}, authorization, "MCP")
        result = {
            "content": [{"type": "text", "text": json.dumps(bundle, ensure_ascii=False)}],
            "structuredContent": bundle,
        }
    else:
        return error(-32601, "Method not found")
    return {"jsonrpc": "2.0", "id": request_id, "result": result}


def http_rule(context):
    routes = json.loads(Path(config["http_routes_file"]).read_text())
    rule = routes[context["tenant_id"]][context["principal"]][context["resource"]]
    if rule["route"] != context["http_route"]:
        raise ValueError
    return rule


def aggregate_http(rule, value):
    if not isinstance(value, list):
        raise ValueError
    summary = {"operation": rule["route"]["operation"], "records": len(value)}
    if "group_by" in rule:
        policy = rule["group_by"]
        field = policy["field"]
        allowed = policy["values"]
        if (
            not isinstance(allowed, list)
            or not 1 <= len(allowed) <= 16
            or not re.fullmatch(r"[A-Za-z][A-Za-z0-9_]{0,31}", field)
            or not all(re.fullmatch(r"[A-Za-z0-9_.-]{1,32}", v) for v in allowed)
        ):
            raise ValueError
        counts = dict.fromkeys(allowed, 0)
        other = 0
        for row in value:
            key = row.get(field) if isinstance(row, dict) else None
            if isinstance(key, str) and key in counts:
                counts[key] += 1
            else:
                other += 1
        summary.update(group=field, counts=counts, other=other)
    return summary


def inspect_http(rule, query=None):
    schema = rule["route"].get("query", {})
    if query is None:
        query = {}
    if (
        not isinstance(schema, dict)
        or not isinstance(query, dict)
        or query.keys() != schema.keys()
        or any(
            not isinstance(schema[k], list) or not isinstance(v, str) or v not in schema[k]
            for k, v in query.items()
        )
    ):
        raise ValueError
    origin = rule["origin"]
    path = rule["route"]["path"]
    if (
        not re.fullmatch(r"https://[a-zA-Z0-9.-]+(?::[0-9]{1,5})?", origin)
        or not re.fullmatch(r"/[a-zA-Z0-9_./~-]{0,239}", path)
        or ".." in path
        or "//" in path
    ):
        raise ValueError
    secret = (
        Fernet(Path(rule["unseal_file"]).read_bytes())
        .decrypt(Path(rule["sealed_file"]).read_bytes())
        .decode("ascii")
    )
    if not secret or not secret.isprintable():
        raise ValueError
    tls = ssl.create_default_context(cafile=rule.get("ca_file"))
    with httpx.stream(
        "GET",
        origin + path,
        params=query,
        verify=tls,
        trust_env=False,
        follow_redirects=False,
        timeout=5,
        headers={
            "Authorization": "Bearer " + secret,
            "Accept": "application/json",
            "Accept-Encoding": "identity",
        },
    ) as response:
        if (
            response.status_code != 200
            or response.headers.get("content-type", "").split(";")[0].strip().lower()
            != "application/json"
            or response.headers.get("content-encoding", "identity") != "identity"
        ):
            raise ValueError
        raw = bytearray()
        for chunk in response.iter_raw():
            if len(raw) + len(chunk) > 262144:
                raise ValueError
            raw.extend(chunk)
    value = json.loads(raw)
    if isinstance(value, dict):
        value = value.get("items")
    return aggregate_http(rule, value)


@app.post("/v1/http.read")
def http_read(body: dict, authorization: str = Header(default="")):
    return invoke(body, authorization, "API", "http.read")


def invoke(body, authorization, transport, capability="repository.read"):

    try:
        context = body["context"]
        ref = {"id": context["run_id"], "epoch": context["lease_epoch"], "transport": transport}
        if set(body) != {"context"} or not authorization.startswith("Bearer "):
            raise ValueError

        def live():
            actual = post(18701, "internal/live", ref, config["core"])
            if actual != context or actual["capability"] != capability:
                raise ValueError
            post(
                18702,
                "v1/verify",
                {"token": authorization[7:], "context": actual},
                config["verify"],
            )

        live()
        rule = (
            http_rule(context)
            if capability == "http.read"
            else config["tenants"][context["tenant_id"]][context["resource"]]
        )
        with sqlite3.connect(config["ledger"], timeout=5) as db:
            db.execute("create table if not exists receipts(run text primary key, report text)")
            fresh = db.execute(
                "insert or ignore into receipts(run) values(?)", (ref["id"],)
            ).rowcount
            db.commit()
            if fresh:
                if capability == "http.read":
                    summary = inspect_http(rule, context.get("query"))
                else:
                    summary = inspect_repo(rule)
                    model(summary, rule, context)
                report = json.dumps(summary, sort_keys=True, ensure_ascii=False)
                db.execute("update receipts set report=? where run=?", (report, ref["id"]))
                db.commit()
            else:
                report = db.execute(
                    "select report from receipts where run=?", (ref["id"],)
                ).fetchone()[0]
                if not report:
                    raise HTTPException(409, "outcome unknown")
        live()
        digest = hashlib.sha256(report.encode()).hexdigest()
        post(18701, "internal/receipt", dict(ref, evidence=digest), config["core"])
        return {"report": report, "evidence": digest}
    except (
        InvalidToken,
        RecursionError,
        ValueError,
        KeyError,
        TypeError,
        IndexError,
        AttributeError,
        httpx.HTTPError,
        subprocess.SubprocessError,
        OSError,
        sqlite3.Error,
    ):
        raise HTTPException(403, "capability unavailable") from None


def archive_call(ctx, rule):
    route = rule["route"]
    submit = ctx["action"] == "sendarchive"
    origin = route["origin"]
    path = route["submit" if submit else "lookup"]
    if (
        ctx["route"] != route
        or not re.fullmatch(r"https://[a-zA-Z0-9.-]+(?::[0-9]{1,5})?", origin)
        or not re.fullmatch(r"/[a-zA-Z0-9_./~-]{0,239}", path)
        or ".." in path
        or "//" in path
        or not re.fullmatch("[0-9a-f]{64}", ctx["digest"])
    ):
        raise ValueError
    key = ctx["request"]
    secret = (
        Fernet(Path(rule["unseal_file"]).read_bytes())
        .decrypt(Path(rule["sealed_file"]).read_bytes())
        .decode("ascii")
    )
    tls = ssl.create_default_context(cafile=rule.get("ca_file"))
    if ctx["action"] == "probearchive":
        with httpx.stream(
            "HEAD",
            origin + path,
            headers={"Authorization": "Bearer " + secret},
            verify=tls,
            trust_env=False,
            follow_redirects=False,
            timeout=4,
        ) as response:
            return {"request": key, "healthy": 200 <= response.status_code < 300}
    if submit:
        # Commit before sending. A missing response must never retry a POST.
        with sqlite3.connect(config["ledger"], timeout=2) as db:
            db.execute("create table if not exists archives(request text primary key)")
            db.execute("insert into archives values(?)", (key,))
    with httpx.stream(
        "POST" if submit else "GET",
        origin + path,
        headers={
            "Authorization": "Bearer " + secret,
            "Idempotency-Key": key,
            "Accept-Encoding": "identity",
            "Cache-Control": "no-store",
        },
        json={"run": ctx["run"], "digest": ctx["digest"]} if submit else None,
        verify=tls,
        follow_redirects=False,
        trust_env=False,
        timeout=4,
    ) as response:
        if (
            response.status_code not in (200, 201)
            or response.headers.get("content-type", "").split(";")[0] != "application/json"
        ):
            raise ValueError
        raw = bytearray()
        for chunk in response.iter_raw():
            if len(raw) + len(chunk) > 4096:
                raise ValueError
            raw.extend(chunk)
    result = json.loads(raw)
    if (
        result["request"] != key
        or result["state"] != "ARCHIVED"
        or result["run"] != ctx["run"]
        or result["digest"] != ctx["digest"]
    ):
        raise ValueError
    return {"request": key, "receipt": str(UUID(result["receipt"]))}


@app.post("/v1/archive")
def archive(body: dict, authorization: str = Header(default="")):
    try:
        if not authorization.startswith("Bearer ") or body["action"] not in (
            "sendarchive",
            "checkarchive",
            "probearchive",
        ):
            raise ValueError
        post(
            18702,
            "v1/archiveverify",
            {"context": body, "token": authorization[7:]},
            config["verify"],
        )
        rules = json.loads(Path(config["archives_file"]).read_text())
        return archive_call(body, rules[body["tenant_id"]][body["principal"]][body["resource"]])
    except (
        ValueError,
        KeyError,
        TypeError,
        AttributeError,
        InvalidToken,
        sqlite3.Error,
        httpx.HTTPError,
        OSError,
        RecursionError,
    ):
        raise HTTPException(409, "archive not confirmed") from None
