"""Disposable PostgreSQL and benchmark nodes on local or SSH Docker contexts."""
import os
import re
import secrets
import subprocess as sp
import time
from contextlib import ExitStack
from pathlib import Path

POSTGRES = "postgres:17-alpine@sha256:84962f84a57fd2e6333de040999ad81cb6497e10bbf428579955fec06c5db325"
RUNNER = "golang:1.26.12-alpine@sha256:4d2cf55d41880773be5cf6ad35fbdd53d3555d44e476a7892594482eac973bbe"
REDIS = "redis:7.4-alpine@sha256:7f7d30b7fdd09467bac58198a1f166dd69789d348d4fe859cccb20e0cf287fbe"


def require(ok: bool, reason: str) -> None:
    if not ok:
        raise RuntimeError(reason)


def contexts(roles: list[str], remote: bool) -> dict[str, str]:
    if not remote:
        return dict.fromkeys(roles, "default")
    hosts = {role: os.environ["LAB_" + role.upper()] for role in roles}
    require(all(re.fullmatch(r"[a-zA-Z0-9][a-zA-Z0-9_.-]*", h) for h in hosts.values())
            and len(set(hosts.values())) == len(roles), "need distinct Docker contexts")
    return hosts


class Lab(ExitStack):
    def __init__(self, roles: list[str], remote: bool):
        super().__init__()
        self.hosts = contexts(roles, remote)
        self.remote = remote
        self.name = "eac-lab-" + secrets.token_hex(8)
        self.ids = {}
        self.password = secrets.token_hex(24)
        self.manager = roles[0]

    def docker(self, role, *args, env=None, data=None, timeout=120):
        cmd = ["docker", "--context", self.hosts[role], *args]
        return sp.check_output(cmd, text=True, timeout=timeout, input=data,
                               env={**os.environ, **(env or {})}).strip()

    def network(self):
        options = []
        if self.remote:
            # SSH aliases alone do not prove independent hosts.
            seen = set()
            for role, host in self.hosts.items():
                endpoint = sp.check_output(["docker", "context", "inspect", host, "--format",
                                            "{{.Endpoints.docker.Host}}"], text=True)
                require(endpoint.startswith("ssh://"), "only SSH contexts are supported")
                info = self.docker(role, "info", "--format",
                                   "{{.Swarm.NodeID}} {{.OSType}} {{.NCPU}} {{.MemTotal}}")
                node, system, cpu, memory = info.split()
                require(system == "linux" and node, "expected a Linux Swarm node")
                boot = self.docker(role, "run", "--rm", "--network", "none", RUNNER,
                                   "cat", "/proc/sys/kernel/random/boot_id")
                require(boot and boot not in seen, "duplicate kernel boot ID")
                seen.add(boot)
                if role.startswith("gw"):
                    require(int(cpu) >= 4 and int(memory) >= 8 * 1024**3, "undersized gateway")
                print(f"role={role} cpus={cpu} memory={memory}", flush=True)
            options = ["--driver", "overlay", "--opt", "encrypted", "--attachable"]
        print(f"lab={self.name} independent={self.remote}", flush=True)
        self.docker(self.manager, "network", "create", "--internal", *options, self.name)
        self.callback(self.remove_network)

    def remove_network(self):
        for attempt in range(10):
            try:
                self.docker(self.manager, "network", "rm", self.name)
                return
            except sp.CalledProcessError:
                if attempt == 9:
                    raise
                time.sleep(1)

    def start(self, role, image, *cmd, options=(), env=None, copies=()):
        args = [arg for key in env or {} for arg in ("-e", key)]
        container = self.docker(role, "create", "--name", self.name + "-" + role,
                                "--network", self.name, "--network-alias", role,
                                *args, *options, image, *cmd, env=env)
        self.ids[role] = container
        self.callback(self.cleanup_node, role, container)
        for src, dest in copies:
            self.docker(role, "cp", str(src), container + ":" + dest)
        self.docker(role, "start", container)

    def cleanup_node(self, role, container):
        if self.ids.get(role) == container:
            self.docker(role, "rm", "-fv", container)

    def sql(self, role, query):
        return self.docker(role, "exec", "-i", self.ids[role], "psql", "-XqAt", "-U",
                           "postgres", "-v", "ON_ERROR_STOP=1", data=query)

    def wait_db(self, role):
        for _ in range(60):
            try:
                self.docker(role, "exec", self.ids[role], "pg_isready", "-h", "127.0.0.1",
                            "-U", "postgres")
                return
            except sp.CalledProcessError:
                time.sleep(1)
        raise RuntimeError("database startup timed out")

    def database(self, *params):
        self.start("db", POSTGRES, "postgres", *params, env={"POSTGRES_PASSWORD": self.password})
        self.wait_db("db")

    def run_to_exit(self, role, timeout=120):
        container = self.ids[role]
        status = self.docker(role, "wait", container, timeout=timeout)
        logs = self.docker(role, "logs", container)
        print(logs, flush=True)
        require(status == "0", role + " failed")
        return logs


def capacity(remote: bool, folder: Path):
    with Lab(["db", "cache", "mock", "gw0", "gw1", "gw2", "load"], remote) as lab:
        lab.network()
        profile = os.getenv("EAC_DB_PROFILE", "default")
        require(profile in ("default", "steady"), "unknown database profile")
        params = ["-c", "shared_buffers=512MB", "-c", "max_wal_size=4GB",
                  "-c", "checkpoint_timeout=15min", "-c", "checkpoint_completion_target=0.95"]
        lab.database(*(params if profile == "steady" else []))
        print(lab.sql("db", """SELECT name||'='||current_setting(name) FROM pg_settings WHERE name IN
              ('checkpoint_timeout','checkpoint_completion_target','max_wal_size','shared_buffers',
               'fsync','synchronous_commit') ORDER BY name"""), flush=True)
        lab.start("cache", REDIS, "redis-server", "--protected-mode", "no")
        password = secrets.token_hex(24)
        lab.sql("db", f"CREATE ROLE bench_gateway LOGIN PASSWORD '{password}';")
        schema = "test_" + secrets.token_hex(12)
        warm, steady = (300, 1800) if remote else (2, 10)
        for role in ("mock", "gw0", "gw1", "gw2", "load"):
            env = {"GOGC": "200", "GOMAXPROCS": "4" if remote else "1"}
            options = []
            test = "TestNetworkNode"
            if role != "mock":
                user, secret = ("postgres", lab.password) if role == "load" else ("bench_gateway", password)
                env.update(EAC_TEST_DATABASE=f"postgres://{user}:{secret}@db/postgres?sslmode=disable&pool_max_conns=8",
                           EAC_TEST_REDIS="cache:6379", EAC_BENCH_SCHEMA=schema)
            if role == "load":
                test = "TestReplicaTraffic"
                env.update(EAC_CAPACITY="1", EAC_NETWORK_BENCH="1", EAC_PACE="1", EAC_RPS="300",
                           EAC_SPILLOVER=os.getenv("EAC_SPILLOVER", "0"),
                           EAC_WARM_SECONDS=str(warm), EAC_RUN_SECONDS=str(steady))
            else:
                env["EAC_BENCH_ROLE"] = "mock" if role == "mock" else "gateway"
            if remote and role.startswith("gw"):
                options = ["--cpus=4", "--memory=8g", "--memory-swap=8g"]
            lab.start(role, RUNNER, "/bench", "-test.timeout=60m", "-test.v", "-test.run", f"^{test}$",
                      env=env, options=options, copies=[(folder / "bench", "/bench"), (folder / role, "/tls")])
            if options:
                limits = lab.docker(role, "inspect", "--format",
                                    "{{.HostConfig.NanoCpus}} {{.HostConfig.Memory}}", lab.ids[role])
                require(limits == "4000000000 8589934592", "missing gateway resource limits")
        logs = lab.run_to_exit("load", 3700)
        count = (warm + steady) * 300
        require("--- PASS: TestReplicaTraffic " in logs and
                f"verified {count} successful reads with paired audit events" in logs,
                "incomplete benchmark")


if __name__ == "__main__":
    import argparse

    parser = argparse.ArgumentParser()
    parser.add_argument("folder", type=Path)
    parser.add_argument("--remote", action="store_true")
    args = parser.parse_args()
    capacity(args.remote, args.folder)
