"""Return to the preferred synchronous replica via Patroni's guarded switchover."""
import base64
import json
import os
import time
import urllib.request
from urllib.error import URLError

client = urllib.request.build_opener(urllib.request.ProxyHandler({}))


def ready(cluster, preferred, leader, members=None):
    nodes = {m["name"]: m for m in cluster["members"]}
    expected = members or {preferred, leader}
    if (set(nodes) != expected or len(cluster["members"]) != len(expected)
            or cluster.get("pause") or cluster.get("scheduled_switchover")):
        return False
    primary, standby = nodes[leader], nodes[preferred]
    for name in expected - {leader}:
        follower = nodes[name]
        if (follower.get("role") != "sync_standby" or follower.get("state") != "streaming"
                or follower.get("lag") != 0 or follower.get("timeline") != primary.get("timeline")):
            return False
    return (
        primary["role"] == "leader" and primary["state"] == "running"
        and standby["role"] == "sync_standby" and standby["state"] == "streaming"
        and standby.get("lag") == 0 and primary.get("timeline") is not None
        and primary["timeline"] == standby.get("timeline")
        and not standby.get("tags", {}).get("nofailover")
    )


def reachable(members, leader):
    """DCS records may outlive an isolated member. Check every role directly."""
    for name in sorted(members):
        role = "primary" if name == leader else "synchronous"
        with client.open(f"http://{name}:8008/{role}", timeout=2) as response:
            if response.status != 200:
                return False
    return True


def main():
    preferred = "queue-a"
    members = {preferred, "queue-b", "queue-c"}
    secret = ("operator:" + os.environ["PATRONI_RESTAPI_PASSWORD"]).encode()
    auth = "Basic " + base64.b64encode(secret).decode()
    stable = None
    while True:
        time.sleep(3)
        try:
            with client.open("http://queue-a:8008/cluster", timeout=2) as response:
                cluster = json.load(response)
            leaders = [m for m in cluster["members"] if m.get("role") == "leader"]
            if len(leaders) != 1 or leaders[0]["name"] not in members - {preferred}:
                stable = None
                continue
            leader = leaders[0]["name"]
            url = "http://" + leader + ":8008"
            if not ready(cluster, preferred, leader, members) or not reachable(members, leader):
                stable = None
                continue
            now = time.monotonic()
            term = (leader, leaders[0]["timeline"])
            if stable is None or stable[0] != term:
                stable = (term, now)
            if now - stable[1] < 30:
                continue
            stable = None
            body = json.dumps({"leader": leader, "candidate": preferred}).encode()
            request = urllib.request.Request(url + "/switchover", body, {
                "Authorization": auth, "Content-Type": "application/json"
            })
            print("queue.failback.requested", flush=True)
            try:
                with client.open(request, timeout=35) as response:
                    print("queue.failback.response", response.status, flush=True)
            finally:
                time.sleep(300)
        except (OSError, URLError, ValueError, KeyError, TypeError, IndexError):
            stable = None


if __name__ == "__main__":
    main()
