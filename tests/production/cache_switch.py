"""Fence a disposable Redis primary and check a replicated replay marker."""
import argparse
import time

from automatic import crash_and_fence, witness
from lab import Lab, REDIS, require
from switchover import fence


def redis(lab, role, commands):
    return lab.docker(role, "exec", "-i", lab.ids[role], "redis-cli", "--raw", "-e",
                      data=commands + "\n")


def promote(lab, automatic=False):
    if automatic:
        crash_and_fence(lab, "cache")
    else:
        fence(lab, "cache")
    require(redis(lab, "replica", "GET proof:fixture") == "1", "unconfirmed replay marker")
    require(redis(lab, "replica", "REPLICAOF NO ONE") == "OK", "replica promotion failed")
    require(redis(lab, "replica", "SET proof:fixture duplicate NX EX 120") == "",
            "replay accepted")
    require(redis(lab, "replica", "SET proof:fresh 1 NX EX 120") == "OK", "new proof rejected")


def setup_cache(lab, roles):
    for role in roles:
        lab.start(role, REDIS, "-ec", """
          exec redis-server --requirepass "$REDISCLI_AUTH" --masterauth "$REDISCLI_AUTH" \
           --appendonly yes --maxmemory-policy noeviction "$@"
        """, "sh", *(["--replicaof", "cache", "6379"] if role != "cache" else []),
                  options=["--entrypoint", "sh", "--user", "redis"],
                  env={"REDISCLI_AUTH": lab.password})
    for _ in range(40):
        if all("master_link_status:up" in redis(lab, r, "INFO replication") for r in roles[1:]):
            break
        time.sleep(1)
    else:
        raise RuntimeError("cache replica did not synchronize")


def drill(remote: bool, automatic: bool = False):
    roles = ["cache", "replica"]
    with Lab(roles + (["witness"] if automatic else []), remote) as lab:
        lab.network()
        if automatic:
            witness(lab)
        setup_cache(lab, roles)
        # WAIT is connection-specific. Both commands must use one client.
        require(redis(lab, "cache", "SET proof:fixture 1 NX EX 120\nWAIT 1 5000") == "OK\n1",
                "missing replica acknowledgement")
        start = time.monotonic()
        promote(lab, automatic)
        print(f"PASS automatic={automatic} cache fenced, replay rejected, fresh marker accepted in {time.monotonic()-start:.2f}s")


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("--remote", action="store_true")
    parser.add_argument("--automatic", action="store_true")
    args = parser.parse_args()
    drill(args.remote, args.automatic)
