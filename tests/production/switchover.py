"""Planned EAC writer handover. Never operate on a pre-existing database."""
import argparse
from pathlib import Path
import time

from automatic import crash_and_fence, witness
from lab import Lab, POSTGRES, RUNNER, require


def fence(lab: Lab, role: str = "db"):
    # A timeout or an unreachable daemon is not proof of isolation.
    old = lab.ids[role]
    lab.docker(role, "stop", "-t", "20", old)
    state = lab.docker(role, "inspect", "--format",
                       "{{.State.Status}} {{.State.ExitCode}} {{.State.Pid}} {{.HostConfig.RestartPolicy.Name}}", old)
    require(state == "exited 0 0 no", "unconfirmed primary fence")


def handover(lab: Lab, lsn: str, automatic: bool = False):
    if automatic:
        crash_and_fence(lab, "db")
    else:
        fence(lab)
    expected = "ready" if automatic else "NOT ready"
    check = f"""SELECT pg_is_in_recovery() AND pg_last_wal_replay_lsn()>='{lsn}'::pg_lsn
        AND {expected} AND schema_version=1 FROM eac_guard WHERE id=1;"""
    require(lab.sql("standby", check) == "t", "missing replay or open gate")
    require(lab.sql("standby", "SELECT pg_promote(true,30)") == "t", "promotion failed")
    if automatic:
        # This network has no app consumers. Close before the first external validation.
        lab.sql("standby", "UPDATE eac_guard SET ready=false WHERE id=1")


def setup_db(lab, replicas):
    lab.database("-c", "wal_level=replica", "-c", "max_wal_senders=4")
    lab.hosts["migrate"] = lab.hosts["db"]
    lab.start("migrate", RUNNER, "/eac", "migrate", copies=[(".pilot/eac4", "/eac")],
              env={"DATABASE_URL": f"postgres://postgres:{lab.password}@db/postgres?sslmode=disable",
                   "ENVIRONMENT": "test"})
    lab.run_to_exit("migrate")
    lab.sql("db", Path("deploy/production/activate.sql").read_text())
    old_epoch = lab.sql("db", "SELECT epoch FROM eac_guard WHERE ready")
    require(bool(old_epoch), "missing original epoch")
    lab.docker("db", "exec", lab.ids["db"], "sh", "-ec",
               """echo 'host replication postgres all scram-sha-256' >> "$PGDATA/pg_hba.conf" """)
    lab.sql("db", "SELECT pg_reload_conf()")
    for role in replicas:
        lab.start(role, POSTGRES, "-ec", """
            pg_basebackup -h db -U postgres -D "$PGDATA/replica" -R -X stream
            pg_verifybackup "$PGDATA/replica"
            exec postgres -D "$PGDATA/replica"
            """, options=["--user", "postgres", "--entrypoint", "sh"], env={"PGPASSWORD": lab.password})
        lab.wait_db(role)
    sync = "ANY 1 (*)" if len(replicas) > 1 else "*"
    lab.sql("db", f"ALTER SYSTEM SET synchronous_standby_names='{sync}'")
    lab.sql("db", "SELECT pg_reload_conf()")
    for _ in range(30):
        count = lab.sql("db", """SELECT count(*) FROM pg_stat_replication
            WHERE state='streaming' AND sync_state IN ('sync','quorum')""")
        if int(count) == len(replicas):
            return old_epoch
        time.sleep(1)
    raise RuntimeError("missing synchronous standby")


def drill(remote: bool, automatic: bool = False):
    roles = ["db", "standby"]
    with Lab(roles + (["witness"] if automatic else []), remote) as lab:
        lab.network()
        if automatic:
            witness(lab)
        old_epoch = setup_db(lab, ("standby",))
        start = time.monotonic()
        # Unplanned failure leaves the original gate open at the time of the crash.
        gate = "true" if automatic else "false"
        lab.sql("db", f"""SET statement_timeout='10s'; SET synchronous_commit='remote_apply';
            BEGIN;
            UPDATE eac_guard SET ready={gate};
            UPDATE control SET data=jsonb_set(data,'{{Blocked,device/agent}}','true');
            INSERT INTO calls(id,instance,tool,request_key,status,receipt)
                VALUES('req','agent','desk','once','SUCCESS',42);
            INSERT INTO events(actor,action,target) VALUES('operator','revoke','agent');
            COMMIT;""")
        lsn = lab.sql("db", "SELECT pg_current_wal_flush_lsn()")
        handover(lab, lsn, automatic)
        evidence = lab.sql("standby", """SELECT NOT pg_is_in_recovery() AND NOT ready
            AND (SELECT data->'Blocked'->>'device/agent' FROM control)='true'
            AND (SELECT count(*) FROM events WHERE action='revoke' AND target='agent')=1
            AND (SELECT receipt FROM calls WHERE id='req' AND status='SUCCESS')=42
            FROM eac_guard WHERE id=1;""")
        require(evidence == "t", "missing business evidence")
        lab.sql("standby", Path("deploy/production/activate.sql").read_text())
        result = lab.sql("standby", f"""INSERT INTO calls(id,instance,tool,request_key,status,receipt)
            VALUES('duplicate','agent','desk','once','SUCCESS',99) ON CONFLICT DO NOTHING;
            SELECT ready AND epoch<>'{old_epoch}' AND (SELECT count(*) FROM calls)=1
                AND (SELECT count(*) FROM events WHERE action='recovery.open')=2
            FROM eac_guard WHERE id=1;""")
        require(result == "t", "epoch or duplicate receipt mismatch")
        print(f"PASS fenced promotion, replay >= {lsn}, revoked, receipt unique, "
              f"epoch rotated, automatic={automatic} interval={time.monotonic()-start:.2f}s")


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("--remote", action="store_true")
    parser.add_argument("--automatic", action="store_true")
    args = parser.parse_args()
    drill(args.remote, args.automatic)
