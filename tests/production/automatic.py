"""Automatic promotion guard for the disposable Docker lab only."""
import json
import re
import time
from concurrent.futures import ThreadPoolExecutor

from lab import Lab, REDIS, require


def check_domains(lab: Lab):
    if lab.remote:
        domains = set()
        for role in lab.hosts:
            labels = json.loads(lab.docker(role, "info", "--format", "{{json .Labels}}"))
            matches = [item for item in labels or []
                       if re.fullmatch(r"eac.domain=[a-zA-Z0-9_.-]+", item)]
            require(len(matches) == 1 and matches[0] not in domains, "missing or duplicate domain")
            domains.add(matches[0])


def witness(lab: Lab, role="witness"):
    if role == "witness":
        check_domains(lab)
    lab.start(role, REDIS, "redis-server", "--bind", "127.0.0.1",
              "--appendonly", "yes", "--appendfsync", "always", "--maxmemory-policy", "noeviction")


def detect(lab: Lab, role: str):
    """Only confirmed exits count. Never treat a lost control connection as a fence."""
    old = lab.ids[role]
    consecutive = 0
    deadline = time.monotonic() + 45
    while time.monotonic() < deadline:
        state = lab.docker(role, "inspect", "--format",
                           "{{.State.Status}} {{.State.Pid}} {{.HostConfig.RestartPolicy.Name}}",
                           old, timeout=5)
        if state == "exited 0 no":
            consecutive += 1
        else:
            consecutive = 0
        if consecutive == 3:
            return
        time.sleep(0.25)
    raise RuntimeError("no confirmed primary failure")


def claim(lab: Lab, role: str):
    old = lab.ids[role]
    # One irreversible claim per lab. No lease expiry can authorize a second promotion.
    ok = lab.docker("witness", "exec", lab.ids["witness"], "redis-cli", "--raw", "-e",
                    "SET", "decision:" + old, lab.name, "NX", timeout=5)
    require(ok == "OK", "promotion not granted")
    discard(lab, role, old)


def discard(lab: Lab, role: str, old: str):
    require(lab.ids[role] == old, "changed primary")
    # Do not force removal. A concurrent restart makes this fail closed.
    require(lab.docker(role, "rm", "-v", old) == old, "old primary still recoverable")
    del lab.ids[role]


def inject_crash(lab: Lab, role: str):
    old = lab.ids[role]
    require(lab.docker(role, "inspect", "--format", "{{.Name}}", old) == "/" + lab.name + "-" + role,
            "unexpected test container")
    with ThreadPoolExecutor(max_workers=1) as pool:
        monitor = pool.submit(detect, lab, role)
        lab.docker(role, "kill", "--signal=KILL", old)
        monitor.result()


def crash_and_fence(lab: Lab, role: str):
    inject_crash(lab, role)
    claim(lab, role)
