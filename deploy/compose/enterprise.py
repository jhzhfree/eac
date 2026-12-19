"""Issue local-only mTLS credentials once. The CA private key is discarded."""
import hashlib
import json
import os
from pathlib import Path
import subprocess
import tempfile


def openssl(*args: str) -> bytes:
    return subprocess.check_output(["openssl", *args], stderr=subprocess.PIPE)


def provision() -> None:
    target = Path(".pilot/mtls")
    if target.exists():
        return
    env = dict(os.environ, ENVIRONMENT="test", ZONE="branch", NETWORK="172.16.0.0/12",
               BACKEND="http://tickets:8080", ENABLE_WRITES="yes",
               ACCOUNTS=json.dumps({"teamA": {"project": "support", "write": True},
                                    "teamB": {"project": "support", "write": False}}))
    env["EAC_BAO"] = os.getenv("WORKER_BAO", "")
    env["MCP_SOURCES"] = os.getenv("WORKER_MCP_SOURCES", "")
    env["REST_CONNECTORS"] = os.getenv("WORKER_REST_CONNECTORS", "")
    env["REST_SECRETS"] = os.getenv("WORKER_REST_SECRETS", "")
    profile = subprocess.check_output([".pilot/worker", "profile"], env=env, text=True).strip()
    with tempfile.TemporaryDirectory(dir=".pilot") as root:
        base = Path(root)
        tmp = base / "mtls"
        tmp.mkdir(mode=0o700)
        ca = str(base / "ca.key")
        cert = str(base / "ca.crt")
        openssl("req", "-x509", "-newkey", "ed25519", "-nodes", "-keyout", ca, "-out", cert,
                "-subj", "/CN=EAC Local Worker CA", "-days", "90")
        for peer, usage in [("hub", "serverAuth"), ("worker", "clientAuth")]:
            folder = tmp / peer
            folder.mkdir()
            (folder / "ca.crt").write_bytes(Path(cert).read_bytes())
            ext = base / "ext"
            ext.write_text(f"extendedKeyUsage={usage}\nsubjectAltName=DNS:eac\n")
            csr = str(base / "req")
            openssl("req", "-new", "-newkey", "ed25519", "-nodes", "-subj", "/CN=" + peer,
                    "-keyout", str(folder / "tls.key"), "-out", csr)
            openssl("x509", "-req", "-in", csr, "-CA", cert, "-CAkey", ca, "-CAcreateserial",
                    "-days", "90", "-extfile", str(ext), "-out", str(folder / "tls.crt"))
        key = str(base / "signing")
        openssl("genpkey", "-algorithm", "ed25519", "-out", key)
        (tmp / "hub/seed").write_bytes(openssl("pkey", "-in", key, "-outform", "DER")[-32:])
        (tmp / "worker/signing.pub").write_bytes(
            openssl("pkey", "-in", key, "-pubout", "-outform", "DER")[-32:])
        der = openssl("x509", "-in", str(tmp / "worker/tls.crt"), "-outform", "DER")
        binding = dict(tenant="pilot", environment="test", zone="branch", profile=profile,
                       certificate=hashlib.sha256(der).hexdigest())
        (tmp / "hub/routes.json").write_text(json.dumps([binding]))
        # Only the two leaf directories are mounted in the non-root containers.
        for path in tmp.glob("*/*"):
            path.chmod(0o444)
        for path in tmp.iterdir():
            path.chmod(0o555)
        tmp.rename(target)


if __name__ == "__main__":
    provision()
