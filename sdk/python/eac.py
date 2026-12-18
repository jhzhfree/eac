"""Synchronous EAC ticket client for Python 3.11+."""
import http.client
import json
import re
from typing import Any
from urllib.parse import urlsplit


class Error(Exception):
    """Stable EAC error code, without upstream content."""


def _error(value: object) -> Error:
    if isinstance(value, str) and re.fullmatch("[A-Z_]{2,64}", value):
        return Error(value)
    return Error("INVALID_RESPONSE")


class Client:
    def __init__(self, origin: str, service: str, token: str, timeout: float = 5) -> None:
        url = urlsplit(origin)
        if (not url.hostname or url.username is not None or not token or timeout <= 0
                or origin != f"{url.scheme}://{url.netloc}"
                or not re.fullmatch("[a-zA-Z0-9_-]{1,64}", service)
                or not (url.scheme == "https" or
                        (url.scheme == "http" and url.hostname == "127.0.0.1"))):
            raise Error("INVALID_CONFIGURATION")
        self._url, self._service, self._token, self._timeout = url, service, token, timeout

    def call(self, protocol: str, tool: str, args: dict[str, Any]) -> dict[str, Any]:
        if (protocol not in ("mcp", "rest") or not isinstance(args, dict)
                or not re.fullmatch("[a-zA-Z0-9_-]{1,64}", tool)):
            raise Error("INVALID_ARGUMENT")
        path = f"/v1/call/{self._service}/{tool}"
        payload = args
        if protocol == "mcp":
            path = f"/mcp/{self._service}"
            payload = {"id": 1, "jsonrpc": "2.0", "method": "tools/call",
                       "params": {"name": tool, "arguments": args}}
        factory = (http.client.HTTPSConnection if self._url.scheme == "https"
                   else http.client.HTTPConnection)
        conn = factory(self._url.netloc, timeout=self._timeout)
        try:
            conn.request("POST", path, json.dumps(payload, allow_nan=False), {
                "Authorization": "Bearer " + self._token,
                "Content-Type": "application/json", "Accept": "application/json, text/event-stream"})
            response = conn.getresponse()
            raw = response.read(65537)
            if len(raw) > 65536:
                raise Error("INVALID_RESPONSE")
            data = json.loads(raw)
            if response.status not in (200, 202):
                raise _error(data.get("code"))
            if protocol == "mcp":
                result = data["result"]
                content, = result["content"]
                if data["id"] != 1 or data["jsonrpc"] != "2.0" or content["type"] != "text":
                    raise Error("INVALID_RESPONSE")
                if result.get("isError"):
                    raise _error(content["text"])
                data = json.loads(content["text"])
            if (not isinstance(data["invocationId"], str) or not data["invocationId"]
                    or not re.fullmatch("[A-Z_]{2,64}", data["status"])):
                raise Error("INVALID_RESPONSE")
            return data
        except (OSError, http.client.HTTPException):
            raise Error("TRANSPORT_ERROR") from None
        except (ValueError, TypeError, KeyError, AttributeError):
            raise Error("INVALID_RESPONSE") from None
        finally:
            conn.close()
