"""Integration probe for the real Go gateway test handler with a mock provider."""

import json
import os
import tempfile
from pathlib import Path
from uuid import uuid4

from cryptography.fernet import Fernet


def probe():
    with tempfile.TemporaryDirectory() as d:
        folder = Path(d)
        key = Fernet.generate_key()
        (folder / "key").write_bytes(key)
        (folder / "sealed").write_bytes(Fernet(key).encrypt(b"test-fixture"))
        config = folder / "broker.json"
        config.write_text(
            json.dumps(
                {
                    "gateway": {
                        "model": "mock-text",
                        "url": os.environ["P1_URL"],
                        "sealed_file": str(folder / "sealed"),
                        "unseal_file": str(folder / "key"),
                    }
                }
            )
        )
        os.environ["EDWP_BROKER_POLICY"] = str(config)
        import broker

        ctx = {"run_id": str(uuid4()), "budget_ref": str(uuid4())}
        summary = {"files": 10, "commit": "hidden"}
        rule = {"profile": "public-summary", "classification": "PRIVATE"}
        try:
            broker.model(summary, rule, ctx)
        except ValueError:
            pass
        else:
            raise AssertionError("sensitive request allowed")
        rule["classification"] = "PUBLIC"
        broker.model(summary, rule, ctx)
        assert (
            summary["tokens"] == 4
            and summary["budget"] == ctx["budget_ref"]
            and summary["model_request"]
        )
        assert summary["advice"] == "mockmock"


if __name__ == "__main__":
    probe()
