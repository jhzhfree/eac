"""Return to the preferred synchronous replica via Patroni's guarded switchover."""
import base64
import json
import os
import time
import urllib.request
from urllib.error import URLError

client = urllib.request.build_opener(urllib.request.ProxyHandler({}))


def ready(cluster, preferred, leader):
    nodes = {m["name"]: m for m in cluster["members"]}
    if set(nodes) != {preferred, leader} or cluster.get("pause") or cluster.get("scheduled_switchover"):
        return False
    primary, standby = nodes[leader], nodes[preferred]
    return (
        primary["role"] == "leader" and primary["state"] == "running"
        and standby["role"] == "sync_standby" and standby["state"] == "streaming"
        and standby.get("lag") == 0 and primary.get("timeline") is not None
        and primary["timeline"] == standby.get("timeline")
        and not standby.get("tags", {}).get("nofailover")
    )


def main():
    preferred, leader = "queue-a", "queue-b"
    url = "http://" + leader + ":8008"
    secret = ("operator:" + os.environ["PATRONI_RESTAPI_PASSWORD"]).encode()
    auth = "Basic " + base64.b64encode(secret).decode()
    stable = None
    while True:
        time.sleep(3)
        try:
            with client.open(url + "/cluster", timeout=2) as response:
                cluster = json.load(response)
            if not ready(cluster, preferred, leader):
                stable = None
                continue
            now = time.monotonic()
            if stable is None or stable[0] != cluster["members"][0]["timeline"]:
                stable = (cluster["members"][0]["timeline"], now)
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
