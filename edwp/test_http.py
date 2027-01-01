"""Exercise response limits and destination policy without network access."""

import importlib.util
import os
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import httpx
from cryptography.fernet import Fernet


class ReadTest(unittest.TestCase):
    def setUp(self):
        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        root = Path(folder.name)
        (root / "policy").write_text("{}")
        spec = importlib.util.spec_from_file_location(
            "pilot_http", Path(__file__).with_name("broker.py")
        )
        self.broker = importlib.util.module_from_spec(spec)
        with patch.dict(os.environ, EDWP_BROKER_POLICY=str(root / "policy")):
            spec.loader.exec_module(self.broker)
        key = Fernet.generate_key()
        (root / "key").write_bytes(key)
        (root / "token").write_bytes(Fernet(key).encrypt(b"test"))
        self.rule = {
            "origin": "https://example.invalid",
            "route": {"path": "/orders", "operation": "orders"},
            "unseal_file": root / "key",
            "sealed_file": root / "token",
        }

    def test_parameter_allowlist(self):
        self.rule["route"]["query"] = {"status": ["open", "closed"]}
        with patch.object(httpx, "stream") as stream:
            for query in (
                {},
                {"status": "all"},
                {"status": ["open"]},
                {"status": "open", "expand": "owner"},
            ):
                with self.assertRaises(ValueError):
                    self.broker.inspect_http(self.rule, query)
            stream.assert_not_called()

    def test_private_categories(self):
        rows = [{"status": "open", "owner": "PRIVATE"}, {"status": "PRIVATE"}, None, {"status": []}]
        self.assertEqual(
            self.broker.aggregate_http(self.rule, rows), {"operation": "orders", "records": 4}
        )
        self.rule["group_by"] = {"field": "status", "values": ["open", "closed"]}
        self.assertEqual(
            self.broker.aggregate_http(self.rule, rows),
            {
                "operation": "orders",
                "records": 4,
                "group": "status",
                "counts": {"open": 1, "closed": 0},
                "other": 3,
            },
        )

    def test_fixed_destination(self):
        with patch.object(httpx, "stream") as stream:
            for origin in [
                "http://example.invalid",
                "https://user@example.invalid",
                "https://example.invalid/override",
            ]:
                with self.assertRaises(ValueError):
                    self.broker.inspect_http(dict(self.rule, origin=origin))
            stream.assert_not_called()

    def test_response_limits(self):
        for status, kind, body in [
            (302, "application/json", b"[]"),
            (200, "text/plain", b"[]"),
            (200, "application/json", b"{}"),
            (200, "application/json", b" " * 262144 + b"[]"),
        ]:
            with patch.object(httpx, "stream") as stream:
                response = stream.return_value.__enter__.return_value
                response.status_code = status
                response.headers = {"content-type": kind}
                response.iter_raw.return_value = [body]
                with self.assertRaises(ValueError):
                    self.broker.inspect_http(self.rule)
                self.assertFalse(stream.call_args.kwargs["follow_redirects"])


if __name__ == "__main__":
    unittest.main()
