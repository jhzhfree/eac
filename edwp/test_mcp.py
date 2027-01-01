"""Local protocol checks without a repository, tenant credentials or live services."""

import importlib.util
import json
import os
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

from fastapi.testclient import TestClient


class ConnectorTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        spec = importlib.util.spec_from_file_location(
            "pilot_broker", Path(__file__).with_name("broker.py")
        )
        cls.broker = importlib.util.module_from_spec(spec)
        with tempfile.TemporaryDirectory() as folder:
            policy = Path(folder) / "policy.json"
            policy.write_text("{}")
            with patch.dict(os.environ, EDWP_BROKER_POLICY=str(policy)):
                spec.loader.exec_module(cls.broker)
        cls.client = TestClient(cls.broker.app)

    def rpc(self, method, params):
        return self.client.post(
            "/mcp",
            headers={"Authorization": "Bearer test"},
            json={"jsonrpc": "2.0", "id": 7, "method": method, "params": params},
        ).json()

    def test_discovery(self):
        tools = self.rpc("tools/list", {})["result"]["tools"]
        self.assertEqual([t["name"] for t in tools], ["repository.read"])
        self.assertFalse(tools[0]["inputSchema"]["additionalProperties"])
        self.assertEqual(self.rpc("unknown", {})["error"]["code"], -32601)

    def test_entry_guards(self):
        for headers in (
            {},
            {"Authorization": "Bearer test", "Origin": "https://example.org"},
        ):
            self.assertEqual(
                self.client.post("/mcp", headers=headers, json={}).status_code, 403
            )

    def test_mapping(self):
        context = {"resource": "DEV"}
        params = {
            "name": "repository.read",
            "arguments": dict(context),
            "_meta": {"edwp/context": context},
        }
        bundle = {"report": "{}", "evidence": "example"}
        with patch.object(self.broker, "invoke", return_value=bundle) as invoke:
            for change in (
                {"name": "repository.write"},
                {"arguments": {"resource": "OPS"}},
                {"arguments": {"resource": "DEV", "path": "other"}},
                {"_meta": {}},
            ):
                self.assertEqual(
                    self.rpc("tools/call", params | change)["error"]["code"], -32602
                )
            invoke.assert_not_called()
            result = self.rpc("tools/call", params)["result"]
            invoke.assert_called_once_with({"context": context}, "Bearer test", "MCP")
            self.assertEqual(result["structuredContent"], bundle)
            self.assertEqual(json.loads(result["content"][0]["text"]), bundle)


if __name__ == "__main__":
    unittest.main()
