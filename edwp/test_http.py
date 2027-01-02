"""Exercise response limits and destination policy without network access."""

import importlib.util
import json
import os
import sqlite3
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch
from uuid import uuid4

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

    def archive_case(self):
        route = {
            "origin": "https://example.invalid",
            "submit": "/archive",
            "lookup": "/status",
        }
        rule = dict(self.rule, route=route)
        self.broker.config["ledger"] = str(self.rule["unseal_file"].parent / "ledger.db")
        ctx = {
            "request": str(uuid4()),
            "run": str(uuid4()),
            "digest": "1" * 64,
            "action": "sendarchive",
            "route": route,
        }
        result = {
            "receipt": str(uuid4()),
            "state": "ARCHIVED",
            "request": ctx["request"],
            "run": ctx["run"],
            "digest": ctx["digest"],
        }
        return ctx, rule, result

    def test_probe_only_checks_lookup_without_payload(self):
        ctx, rule, _ = self.archive_case()
        ctx["action"] = "probearchive"
        for code in (204, 302, 503):
            with patch.object(httpx, "stream") as stream:
                stream.return_value.__enter__.return_value.status_code = code
                self.assertEqual(self.broker.archive_call(ctx, rule)["healthy"], code == 204)
                self.assertEqual(
                    stream.call_args.args, ("HEAD", ctx["route"]["origin"] + ctx["route"]["lookup"])
                )
                self.assertFalse(stream.call_args.kwargs["follow_redirects"])
                self.assertNotIn("json", stream.call_args.kwargs)

    def test_archive_timeout_allows_only_lookup(self):
        ctx, rule, result = self.archive_case()
        with patch.object(httpx, "stream", side_effect=httpx.ReadTimeout("receipt lost")) as submit:
            with self.assertRaises(httpx.ReadTimeout):
                self.broker.archive_call(ctx, rule)
            with self.assertRaises(sqlite3.IntegrityError):
                self.broker.archive_call(ctx, rule)
            submit.assert_called_once()
            self.assertEqual(submit.call_args.args[0], "POST")
        with patch.object(httpx, "stream") as lookup:
            response = lookup.return_value.__enter__.return_value
            response.status_code = 200
            response.headers = {"content-type": "application/json"}
            response.iter_raw.return_value = [json.dumps(result).encode()]
            receipt = self.broker.archive_call(dict(ctx, action="checkarchive"), rule)
            self.assertEqual(receipt["receipt"], result["receipt"])
            lookup.assert_called_once()
            self.assertEqual(lookup.call_args.args[0], "GET")

    def test_archive_receipt_and_duplicate_guard(self):
        ctx, rule, result = self.archive_case()
        with patch.object(httpx, "stream") as stream:
            response = stream.return_value.__enter__.return_value
            response.status_code = 201
            response.headers = {"content-type": "application/json"}
            response.iter_raw.return_value = [json.dumps(result).encode()]
            self.assertEqual(self.broker.archive_call(ctx, rule)["receipt"], result["receipt"])
            self.assertEqual(stream.call_args.kwargs["headers"]["Idempotency-Key"], ctx["request"])
            with self.assertRaises(sqlite3.IntegrityError):
                self.broker.archive_call(ctx, rule)
            stream.assert_called_once()
            for key in ("request", "run", "digest", "state"):
                response.iter_raw.return_value = [json.dumps({**result, key: "wrong"}).encode()]
                with self.assertRaises(ValueError):
                    self.broker.archive_call(dict(ctx, action="checkarchive"), rule)
                self.assertEqual(stream.call_args.args[0], "GET")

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
        rows = [
            {"status": "open", "owner": "PRIVATE"},
            {"status": "PRIVATE"},
            None,
            {"status": []},
        ]
        self.assertEqual(
            self.broker.aggregate_http(self.rule, rows),
            {"operation": "orders", "records": 4},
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
