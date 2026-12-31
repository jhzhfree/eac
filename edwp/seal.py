"""Provision a new broker-only credential pair from standard input."""

import os
import sys
from pathlib import Path

from cryptography.fernet import Fernet

if __name__ == "__main__":
    os.umask(0o077)
    value = sys.stdin.buffer.read().strip()
    if not value or b"\n" in value:
        raise SystemExit("expected one project token on stdin")
    key = Fernet.generate_key()
    with Path(sys.argv[1]).open("xb") as f:
        f.write(key)
    with Path(sys.argv[2]).open("xb") as f:
        f.write(Fernet(key).encrypt(value))
