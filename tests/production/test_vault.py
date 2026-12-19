import sys
import unittest
import tempfile
from contextlib import nullcontext
from unittest.mock import patch
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[2] / "deploy/production"))
import vault


class AgeTest(unittest.TestCase):
    def test_boundary(self):
        start = "2026-03-01T13:00:00+08:00"
        self.assertEqual(vault.check_age(start, "2026-03-01T05:15:00Z"), 900)
        for end in ("05:15:00.001Z", "04:59:59Z", "05:15:00"):
            with self.assertRaises(ValueError):
                vault.check_age(start, "2026-03-01T" + end)

    def test_reopened_during_checkpoint(self):
        with tempfile.TemporaryDirectory() as tmp, patch.dict(vault.ENV, {
                "DEPLOYMENT": "fixture", "KEY_VERSION": "v1", "EAC_DB": "app",
                "IDENTITY_DB": "id", "CONFIG_BUNDLE": "fixture"}), \
                patch.object(vault, "paired_sessions", return_value=nullcontext({"EAC_DB": "one", "IDENTITY_DB": "two"})), \
                patch.object(vault, "sql", return_value=b"t"), patch.object(vault, "sha", return_value="ok"), \
                patch.object(vault, "inventory", return_value={}), patch.object(vault, "seal"), patch.object(vault, "watermark", return_value="0/123"), \
                patch.object(vault, "closed_epoch", side_effect=[b"one", b"two"]):
            folder = Path(tmp) / "backup"
            with self.assertRaisesRegex(RuntimeError, "epoch changed"):
                vault.create(folder, "backup")
            self.assertFalse((folder / "manifest.sig").exists())

    def test_identity_drift(self):
        meta = {"inventory": {"control": {"rows": 1}, "identity": {"rows": 1, "digest": "a", "tables": 1, "sequences": 0}}}
        with patch.object(vault, "inventory", return_value={"rows": 1, "digest": "b", "tables": 1, "sequences": 0}):
            meta["inventory"]["control"] = vault.inventory("EAC_DB")
            with self.assertRaisesRegex(RuntimeError, "identity inventory mismatch"):
                vault.compare_pair(meta)
