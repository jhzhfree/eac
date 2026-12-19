"""Signed, encrypted dual-database checkpoints and independent audit archives."""
import argparse
from contextlib import ExitStack, contextmanager
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess as sp
import tempfile
from datetime import datetime, timezone

ROOT = Path(__file__).resolve().parent
ENV = os.environ
COPY = "COPY (SELECT seq,at,actor,action,target,detail FROM events ORDER BY seq) TO STDOUT"
FILES = {"backup": ["control", "identity", "config"], "archive": ["events"]}


def pg(name: str, db: str, *options: str) -> list[str]:
    args = [name, "-d", ENV[db], *options]
    container = ENV.get("P4_CONTAINER")
    if container and db == "IDENTITY_DB":
        container = ENV.get("P4_IDENTITY_CONTAINER", container)
    if container:
        return ["docker", "exec", "-i", container, *args, "-U", "postgres"]
    return args


def sql(query: str, db: str = "EAC_DB") -> bytes:
    return sp.check_output(pg("psql", db, "-XqAt", "-v", "ON_ERROR_STOP=1"), input=query.encode())


def sha(path: Path) -> str:
    with path.open("rb") as src:
        return hashlib.file_digest(src, "sha256").hexdigest()


def cipher(home: str, label: str) -> list[str]:
    return ["gpg", "--homedir", home, "--batch", "--quiet", "--pinentry-mode", "loopback",
            "--no-symkey-cache", "--passphrase-file", ENV[label.upper() + "_PASSPHRASE"]]


def seal(folder: Path, label: str, source: list[str]) -> None:
    dest = folder / label
    with tempfile.TemporaryDirectory() as home, sp.Popen(source, stdout=sp.PIPE) as proc:
        sp.run([*cipher(home, label), "-o", str(dest), "--cipher-algo", "AES256", "-c"],
               stdin=proc.stdout, check=True)
        if proc.wait() != 0 or dest.stat().st_size == 0:
            raise RuntimeError("incomplete backup")


def signature(folder: Path, sign: bool) -> None:
    action = ["-sign", "-inkey", ENV["SIGNING_KEY"], "-out"] if sign else [
        "-verify", "-pubin", "-inkey", ENV["VERIFY_KEY"], "-sigfile"]
    sp.run(["openssl", "pkeyutl", "-rawin", "-in", str(folder / "manifest.json"),
            *action, str(folder / "manifest.sig")], stdout=sp.DEVNULL, check=True)


def closed_epoch() -> bytes:
    epoch = sql("SELECT epoch FROM eac_guard WHERE id=1 AND NOT ready AND NOT pg_is_in_recovery()").strip()
    if not epoch:
        raise RuntimeError("drain and close the gateway before checkpointing")
    return epoch


def watermark(db: str) -> str:
    lsn = sql("SELECT pg_current_wal_flush_lsn() WHERE NOT pg_is_in_recovery()", db).decode().strip()
    if not re.fullmatch(r"[0-9A-F]+/[0-9A-F]+", lsn):
        raise RuntimeError("missing writable source WAL position")
    return lsn


def check_age(checkpoint: str, incident: str) -> float:
    start, end = datetime.fromisoformat(checkpoint), datetime.fromisoformat(incident)
    if start.tzinfo is None or end.tzinfo is None:
        raise ValueError("timezone required")
    seconds = (end - start).total_seconds()
    if not 0 <= seconds <= 900:
        raise ValueError("checkpoint outside the 15 minute recovery objective")
    return seconds


LOCK_TABLES = r"""
DO $guard$
DECLARE item record;
BEGIN
    FOR item IN SELECT n.nspname,c.relname FROM pg_class c
        JOIN pg_namespace n ON n.oid=c.relnamespace
        WHERE c.relkind IN ('r','p') AND n.nspname NOT LIKE 'pg\_%'
        AND n.nspname<>'information_schema' ORDER BY c.oid
    LOOP
        EXECUTE format('LOCK TABLE ONLY %I.%I IN SHARE MODE NOWAIT',item.nspname,item.relname);
    END LOOP;
END $guard$;
"""


def ask(session, statement: str) -> str:
    session.stdin.write(statement + "\n")
    session.stdin.flush()
    result = session.stdout.readline().strip()
    if not result:
        raise RuntimeError("lost checkpoint session")
    return result


@contextmanager
def paired_sessions(freeze: bool):
    # The same transaction lock in both databases detects alias DSNs and
    # also prevents a second vault operation from reusing either target.
    with ExitStack() as stack:
        sessions = {}
        for db in ("EAC_DB", "IDENTITY_DB"):
            cmd = pg("psql", db, "-XqAt", "-v", "ON_ERROR_STOP=1")
            session = stack.enter_context(sp.Popen(cmd, stdin=sp.PIPE, stdout=sp.PIPE, text=True))
            sessions[db] = session
            if ask(session, "BEGIN; SELECT pg_try_advisory_xact_lock(71475312);") != "t":
                raise RuntimeError("busy or duplicate checkpoint database")
            if freeze:
                if ask(session, LOCK_TABLES + "SELECT 1;") != "1":
                    raise RuntimeError("failed to freeze source tables")
        # Export only after both write barriers are in place.
        snapshots = {}
        if freeze:
            for db, session in sessions.items():
                token = ask(session, "SELECT pg_export_snapshot();")
                if not re.fullmatch(r"[0-9A-F]+-[0-9A-F]+-[0-9]+", token):
                    raise RuntimeError("invalid snapshot")
                snapshots[db] = token
        yield snapshots
        for session in sessions.values():
            if ask(session, "SELECT 1;") != "1":
                raise RuntimeError("lost database guard")
        # Closing psql stdin rolls back both lock-only transactions.


def inventory(db: str, snapshot: str | None = None) -> dict:
    """Hash deterministic table boundaries and sorted row digests, with bounded client memory."""
    setup = "BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY;\n"
    if snapshot is not None:
        if not re.fullmatch(r"[0-9A-F]+-[0-9A-F]+-[0-9]+", snapshot):
            raise RuntimeError("invalid inventory snapshot")
        setup += f"SET TRANSACTION SNAPSHOT '{snapshot}';\n"
    script = setup + (ROOT / "inventory.sql").read_text() + "\nCOMMIT;\n"
    command = pg("psql", db, "-XqAt", "-v", "ON_ERROR_STOP=1")
    tables = rows = sequences = 0
    digest = hashlib.sha256()
    with tempfile.TemporaryFile() as src:
        src.write(script.encode())
        src.seek(0)
        with sp.Popen(command, stdin=src, stdout=sp.PIPE) as proc:
            for line in proc.stdout:
                if not re.fullmatch(rb"(table:|sequence:)?[0-9a-f]{64}\n", line):
                    raise RuntimeError("unexpected database inventory output")
                if line.startswith(b"table:"):
                    tables += 1
                elif line.startswith(b"sequence:"):
                    sequences += 1
                else:
                    rows += 1
                digest.update(line)
            if proc.wait() or tables == 0:
                raise RuntimeError("incomplete database inventory")
    return {"tables": tables, "rows": rows, "sequences": sequences, "digest": digest.hexdigest()}


def compare_pair(meta: dict) -> None:
    for label, db in (("control", "EAC_DB"), ("identity", "IDENTITY_DB")):
        measured = inventory(db)
        if measured != meta["inventory"][label]:
            raise RuntimeError(f"restored {label} inventory mismatch")
        print(f"verified {label} tables={measured['tables']} rows={measured['rows']} "
              f"sequences={measured['sequences']}")



def create(folder: Path, kind: str) -> None:
    folder.mkdir(mode=0o700, exist_ok=False)
    info = {"type": kind, "utc": datetime.now(timezone.utc).isoformat(),
            "deployment": ENV["DEPLOYMENT"], "keyVersion": ENV["KEY_VERSION"]}
    if kind == "backup":
        info["barrier"] = "paired-share-v2"
        info["inventory"] = {}
        with paired_sessions(True) as snapshots:
            epoch = closed_epoch()
            if sql("SELECT to_regnamespace('eac_restore_pending') IS NULL").strip() != b"t":
                raise RuntimeError("partial restore cannot be backed up")
            bundle = Path(ENV["CONFIG_BUNDLE"])
            digest = sha(bundle)
            info["configDigest"] = digest
            info["wal"] = {}
            for label, db in [("control", "EAC_DB"), ("identity", "IDENTITY_DB")]:
                before = watermark(db)
                info["inventory"][label] = inventory(db, snapshots[db])
                seal(folder, label, pg("pg_dump", db, "-Fc", "--no-owner", "--no-acl", "--snapshot", snapshots[db]))
                info["wal"][label] = {"before": before, "after": watermark(db)}
            seal(folder, "config", ["cat", "--", ENV["CONFIG_BUNDLE"]])
            if digest != sha(bundle):
                raise RuntimeError("configuration changed during checkpoint")
            if closed_epoch() != epoch:
                raise RuntimeError("gateway epoch changed during checkpoint")
        info["completed"] = datetime.now(timezone.utc).isoformat()
    else:
        seal(folder, "events", pg("psql", "EAC_DB", "-XqAt", "-v", "ON_ERROR_STOP=1", "-c", COPY))
    info["sha256"] = {x: sha(folder / x) for x in FILES[kind]}
    (folder / "manifest.json").write_text(json.dumps(info, sort_keys=True))
    signature(folder, True)


def verify(folder: Path, kind: str) -> dict:
    signature(folder, False)
    meta = json.loads((folder / "manifest.json").read_text())
    if (meta["type"] != kind or meta["deployment"] != ENV["DEPLOYMENT"]
            or meta["keyVersion"] != ENV["KEY_VERSION"]
            or meta["sha256"] != {x: sha(folder / x) for x in FILES[kind]}):
        raise RuntimeError("archive mismatch")
    return meta


def restore(folder: Path, config: Path, incident: str | None = None) -> None:
    meta = verify(folder, "backup")
    if incident is not None:
        if meta.get("barrier") != "paired-share-v2":
            raise RuntimeError("incident restore requires verified paired inventory")
        age = check_age(meta["utc"], incident)
        if "completed" not in meta or datetime.fromisoformat(meta["completed"]) > datetime.fromisoformat(incident):
            raise RuntimeError("checkpoint not complete at incident")
        print(f"checkpoint_age_seconds={age:.3f}")
    with paired_sessions(False):
        restore_pair(folder, config, meta)
    sql("DROP SCHEMA eac_restore_pending")


def restore_pair(folder: Path, config: Path, meta: dict) -> None:
    if config.exists() or ENV["EAC_DB"] == ENV["IDENTITY_DB"]:
        raise RuntimeError("use distinct empty recovery targets")
    for db in ["EAC_DB", "IDENTITY_DB"]:
        if sql(r"""SELECT count(*) FROM pg_class c JOIN pg_namespace n ON c.relnamespace=n.oid
            WHERE n.nspname NOT LIKE 'pg\_%' AND n.nspname<>'information_schema'""", db).strip() != b"0":
            raise RuntimeError("recovery targets must be empty")
    with tempfile.TemporaryDirectory() as home:
        # Check all keys and ciphertext before writing either database.
        for label in FILES["backup"]:
            sp.run([*cipher(home, label), "-d", str(folder / label)], stdout=sp.DEVNULL, check=True)
        # This marker survives a lost session or a partially committed restore.
        sql("CREATE SCHEMA eac_restore_pending")
        for label, db in [("control", "EAC_DB"), ("identity", "IDENTITY_DB")]:
            with sp.Popen([*cipher(home, label), "-d", str(folder / label)], stdout=sp.PIPE) as proc:
                sp.run(pg("pg_restore", db, "-1", "--no-owner", "--no-acl"), stdin=proc.stdout, check=True)
                if proc.wait() != 0:
                    raise RuntimeError("decrypt failed")
        if meta.get("barrier") == "paired-share-v2":
            compare_pair(meta)
        elif meta.get("barrier") not in (None, "paired-share-v1"):
            raise RuntimeError("unsupported checkpoint format")
        else:
            print("WARNING legacy checkpoint lacks paired inventory")
        closed_epoch()
        sql((ROOT / "recover.sql").read_text())
        with tempfile.TemporaryDirectory(dir=config.parent) as staging:
            candidate = Path(staging) / "bundle"
            with candidate.open("xb") as out:
                sp.run([*cipher(home, "config"), "-d", str(folder / "config")], stdout=out, check=True)
                os.fsync(out.fileno())
            if meta.get("barrier") == "paired-share-v2" and sha(candidate) != meta["configDigest"]:
                raise RuntimeError("restored configuration mismatch")
            os.link(candidate, config)


def audit(folder: Path, days: int | None) -> None:
    verify(folder, "archive")
    if days is not None and not 1 <= days <= 36500:
        raise ValueError("invalid retention")
    # Restore the signed snapshot into an isolated staging table. Compare every field.
    with tempfile.TemporaryDirectory() as home, tempfile.TemporaryFile() as script:
        script.write(b"BEGIN; CREATE TEMP TABLE snapshot AS SELECT * FROM events WITH NO DATA;\nCOPY snapshot FROM STDIN;\n")
        script.flush()
        sp.run([*cipher(home, "events"), "-d", str(folder / "events")], stdout=script, check=True)
        script.write(b"\\.\nALTER TABLE snapshot ADD PRIMARY KEY(seq);\n")
        script.write(b"""DO $$ BEGIN IF EXISTS (SELECT FROM snapshot s LEFT JOIN events e USING(seq)
          WHERE e.seq IS NULL OR ROW(s.*) IS DISTINCT FROM ROW(e.*))
          THEN RAISE EXCEPTION 'audit mismatch'; END IF; END $$;
          SELECT count(*) FROM snapshot;
        """)
        if days is not None:
            script.write(f"""LOCK TABLE eac_legal_hold IN SHARE MODE;
            WITH gone AS (DELETE FROM events e USING snapshot s
            WHERE e.seq=s.seq AND ROW(e.*) IS NOT DISTINCT FROM ROW(s.*)
            AND e.at < now()-make_interval(days=>{days})
            AND NOT EXISTS(SELECT FROM eac_legal_hold h WHERE h.seq=e.seq)
            AND NOT EXISTS(SELECT FROM calls c WHERE c.id=e.target AND c.status IN
            ('UNKNOWN','RUNNING','QUEUED','DISPATCHING','PENDING_APPROVAL','LEASED')) RETURNING e.seq)
            INSERT INTO events(actor,action,target,detail)
            SELECT current_user,'archive.retention','{sha(folder/"manifest.json")}',
            jsonb_build_object('deleted',count(*),'days',{days}) FROM gone;
            """.encode())
        script.write(b"COMMIT;\n")
        script.seek(0)
        sp.run(pg("psql", "EAC_DB", "-XqAt", "-v", "ON_ERROR_STOP=1"), stdin=script, check=True)


def main() -> None:
    os.umask(0o077)
    parser = argparse.ArgumentParser()
    parser.add_argument("command", choices=["backup", "archive", "verify-backup", "restore", "verify-archive", "prune"])
    parser.add_argument("folder", type=Path)
    parser.add_argument("--days", type=int, default=180)
    parser.add_argument("--config-out", type=Path)
    parser.add_argument("--incident-at", help="ISO 8601 incident with timezone, enforce 15 minute objective")
    args = parser.parse_args()
    if args.incident_at is not None and args.command != "restore":
        parser.error("--incident-at requires restore")
    if not re.fullmatch(r"[A-Za-z0-9_-]{1,64}", ENV["DEPLOYMENT"]):
        parser.error("invalid deployment")
    if args.command in FILES:
        create(args.folder, args.command)
    elif args.command == "restore":
        if not args.config_out:
            parser.error("missing --config-out")
        restore(args.folder, args.config_out, args.incident_at)
    elif args.command == "verify-backup":
        verify(args.folder, "backup")
    else:
        audit(args.folder, args.days if args.command == "prune" else None)


if __name__ == "__main__":
    main()
