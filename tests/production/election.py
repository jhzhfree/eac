"""Single-incident election and TCP route drill on disposable nodes only."""
import argparse
from pathlib import Path
import subprocess as sp
import time

from automatic import check_domains, discard, inject_crash, witness
from cache_switch import redis, setup_cache
from lab import Lab, require
from switchover import setup_db

NGINX = "nginx:1.28-alpine@sha256:a8b39bd9cf0f83869a2162827a0caf6137ddf759d50a171451b335cecc87d236"
VOTERS = ("vote0", "vote1", "vote2")


def choose(positions, floor):
    valid = [(offset, role) for role, offset in positions.items() if offset >= floor]
    require(bool(valid), "no caught-up candidate")
    return max(valid)[1]


def elect(lab, primary, winner):
    old = lab.ids[primary]
    value = lab.ids[winner]
    require(len({lab.ids[r] for r in VOTERS}) == 3, "duplicate voter")
    votes = 0
    for role in VOTERS:
        try:
            # A voter persists exactly one candidate for the original container.
            result = lab.docker(role, "exec", lab.ids[role], "redis-cli", "--raw", "-e",
                                "SET", "leader:" + old, value, "NX", timeout=5)
            votes += result == "OK"
        except (sp.CalledProcessError, sp.TimeoutExpired):
            continue
    require(votes >= 2, "no majority")
    discard(lab, primary, old)
    print(f"majority={votes}/3 winner={winner} old_writer_fenced=true", flush=True)


def route(lab, target, port, initial=False):
    # A reload only affects new connections. No client can contact the
    # promoted service through this listener before verification finishes.
    require(target in lab.ids and port in (5432, 6379), "invalid route")
    config = f"""worker_processes 1;
events {{ worker_connections 128; }}
stream {{
    server {{
        listen {port};
        proxy_connect_timeout 2s;
        proxy_timeout 10s;
        proxy_next_upstream off;
        proxy_pass {target}:{port};
    }}
}}
"""
    if initial:
        lab.start("writer", NGINX, "-ec", """
            while [ ! -f /tmp/active.conf ]; do sleep 0.1; done
            exec nginx -c /tmp/active.conf -g 'daemon off;'
        """, options=["--entrypoint", "sh"])
    lab.docker("writer", "exec", "-i", lab.ids["writer"], "sh", "-ec", """
        {
          if nginx -V 2>&1 | grep -q -- '--with-stream=dynamic'; then
            echo 'load_module /usr/lib/nginx/modules/ngx_stream_module.so;'
          fi
          cat
        } >/tmp/next.conf
        nginx -t -q -c /tmp/next.conf
        mv /tmp/next.conf /tmp/active.conf
        if [ -s /var/run/nginx.pid ]; then nginx -c /tmp/active.conf -s reload; fi
    """, data=config)


def wait_read(probe, expected):
    for _ in range(30):
        try:
            if probe() == expected:
                return
        except sp.CalledProcessError:
            pass
        time.sleep(0.25)
    raise RuntimeError("writer route did not converge")


def lose_primary(lab, primary):
    # Lose the primary's local vote as well as the writer process.
    lab.docker("vote0", "stop", "-t", "5", lab.ids["vote0"])
    inject_crash(lab, primary)


def postgres(lab, replicas):
    epoch = setup_db(lab, replicas)
    role = replicas[0]

    def traffic(statement):
        return lab.docker(role, "exec", "-i", "-e", "PGPASSWORD", lab.ids[role],
                          "psql", "-XqAt", "-h", "writer", "-U", "postgres", "-v", "ON_ERROR_STOP=1",
                          env={"PGPASSWORD": lab.password}, data=statement, timeout=8)

    route(lab, "db", 5432, True)
    current = "SELECT epoch FROM eac_guard WHERE ready AND NOT pg_is_in_recovery()"
    wait_read(lambda: traffic(current), epoch)
    # Pause the preferred candidate so the election must use the other one.
    lab.sql(role, "SELECT pg_wal_replay_pause()")
    lab.sql("db", "SELECT pg_switch_wal()")
    wait_read(lambda: lab.sql(role, "SELECT pg_get_wal_replay_pause_state()"), "paused")
    traffic("""SET statement_timeout='10s'; SET synchronous_commit='remote_apply';
        BEGIN;
        UPDATE control SET data=jsonb_set(data,'{Blocked,device/agent}','true');
        INSERT INTO calls(id,instance,tool,request_key,status,receipt)
            VALUES('req','agent','desk','once','SUCCESS',42);
        INSERT INTO events(actor,action,target) VALUES('operator','revoke','agent');
        COMMIT;""")
    floor = int(traffic("SELECT pg_current_wal_flush_lsn()-'0/0'::pg_lsn"))
    start = time.monotonic()
    lose_primary(lab, "db")
    positions = {}
    for name in replicas:
        replay = lab.sql(name, """SELECT pg_last_wal_replay_lsn()-'0/0'::pg_lsn
            FROM eac_guard WHERE pg_is_in_recovery() AND NOT pg_is_wal_replay_paused()
            AND ready AND schema_version=1""")
        if replay:
            positions[name] = int(replay)
    winner = choose(positions, floor)
    elect(lab, "db", winner)
    require(lab.sql(winner, "SELECT pg_promote(true,30)") == "t", "promotion failed")
    lab.sql(winner, "UPDATE eac_guard SET ready=false")
    evidence = lab.sql(winner, """SELECT NOT pg_is_in_recovery() AND NOT ready
        AND (SELECT data->'Blocked'->>'device/agent' FROM control)='true'
        AND (SELECT count(*) FROM events WHERE action='revoke')=1
        AND (SELECT receipt FROM calls WHERE id='req' AND status='SUCCESS')=42 FROM eac_guard""")
    require(evidence == "t", "lost revocation or receipt")
    lab.sql(winner, Path("deploy/production/activate.sql").read_text())
    new_epoch = lab.sql(winner, current)
    require(new_epoch and new_epoch != epoch, "stale epoch")
    route(lab, winner, 5432)
    wait_read(lambda: traffic(current), new_epoch)
    require(traffic("""INSERT INTO calls(id,instance,tool,request_key,status,receipt)
        VALUES('dup','agent','desk','once','SUCCESS',99) ON CONFLICT DO NOTHING;
        INSERT INTO events(actor,action,target) VALUES('probe','routed','req');
        SELECT count(*)=1 AND max(receipt)=42 FROM calls""") == "t", "duplicate write")
    require(lab.sql(winner, "SELECT count(*) FROM events WHERE action='routed'") == "1",
            "routed write missing")
    print(f"PASS writer:5432 paused candidate excluded, epoch and receipt verified, "
          f"reconnected write in {time.monotonic()-start:.2f}s")


def cache(lab, replicas):
    setup_cache(lab, ["cache", *replicas])
    role = replicas[0]

    def traffic(command):
        return lab.docker(role, "exec", "-i", lab.ids[role], "redis-cli", "--raw", "-e", "-h",
                          "writer", data=command + "\n", timeout=8)

    route(lab, "cache", 6379, True)
    wait_read(lambda: traffic("PING"), "PONG")
    require(traffic("SET proof:fixture 1 NX EX 120\nWAIT 2 5000") == "OK\n2", "missing replicas")
    start = time.monotonic()
    lose_primary(lab, "cache")
    positions = {}
    for name in replicas:
        state = dict(line.split(":", 1) for line in redis(lab, name, "INFO replication").splitlines()
                     if ":" in line)
        if state["role"] == "slave" and redis(lab, name, "GET proof:fixture") == "1":
            positions[name] = int(state["slave_repl_offset"])
    winner = choose(positions, 0)
    elect(lab, "cache", winner)
    require(redis(lab, winner, "REPLICAOF NO ONE") == "OK", "promotion failed")
    require(redis(lab, winner, "ROLE").splitlines()[0] == "master" and
            redis(lab, winner, "GET proof:fixture") == "1", "invalid elected cache")
    route(lab, winner, 6379)
    wait_read(lambda: traffic("GET proof:fixture"), "1")
    require(traffic("SET proof:fixture duplicate NX EX 120") == "", "replay accepted")
    require(traffic("SET proof:fresh 1 NX EX 120") == "OK" and redis(lab, winner, "GET proof:fresh") == "1",
            "missing new write")
    print(f"PASS writer:6379 replay rejected, reconnected write in {time.monotonic()-start:.2f}s")


def drill(remote, roles, test):
    with Lab(roles, remote) as lab:
        lab.network()
        check_domains(lab)
        for voter, host in zip(VOTERS, roles, strict=True):
            lab.hosts[voter] = lab.hosts[host]
            witness(lab, voter)
        lab.hosts["writer"] = lab.hosts[roles[-1]]
        test(lab, roles[1:])


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("--remote", action="store_true")
    args = parser.parse_args()
    drill(args.remote, ["db", "standby", "alternate"], postgres)
    drill(args.remote, ["cache", "replica", "alternate"], cache)
