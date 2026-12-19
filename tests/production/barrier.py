"""Exercise both real checkpoint locks on the disposable recovery sources."""
from pathlib import Path
import os
import sys
import subprocess as sp
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[2] / "deploy/production"))
import vault

with vault.paired_sessions(True):
    for db, table in (("EAC_DB", "control"), ("IDENTITY_DB", "identity_fixture")):
        cmd = vault.pg("psql", db, "-XqAt", "-v", "ON_ERROR_STOP=1", "-v", "VERBOSITY=verbose")
        probe = sp.run(cmd, text=True, capture_output=True,
                       input=f"BEGIN; LOCK TABLE {table} IN ROW EXCLUSIVE MODE NOWAIT; ROLLBACK;")
        if not probe.returncode or "55P03" not in probe.stderr:
            raise RuntimeError("expected lock_not_available on " + table)

with patch.dict(os.environ, IDENTITY_DB=os.environ["EAC_DB"],
                P4_IDENTITY_CONTAINER=os.environ["P4_CONTAINER"]):
    try:
        with vault.paired_sessions(False):
            raise AssertionError("duplicate database accepted")
    except RuntimeError as error:
        if "duplicate" not in str(error):
            raise
print("PASS both source write barriers and duplicate target refusal")

before = vault.inventory("IDENTITY_DB")
vault.sql("UPDATE identity_fixture SET disabled=true WHERE id='demo'", "IDENTITY_DB")
after = vault.inventory("IDENTITY_DB")
vault.sql("UPDATE identity_fixture SET disabled=false WHERE id='demo'", "IDENTITY_DB")
if before["rows"] != after["rows"] or before["digest"] == after["digest"]:
    raise RuntimeError("missed same-count identity change")
if vault.inventory("IDENTITY_DB") != before:
    raise RuntimeError("nondeterministic identity inventory")
print("PASS identity inventory detects value changes at equal row count")
