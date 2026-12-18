"""Create local-only bootstrap credentials once. Never rotate a live volume here."""
import json
import os
import secrets
from pathlib import Path

os.chdir(Path(__file__).resolve().parent)
os.umask(0o077)
env = Path(".env")
seed = Path(".local/init_data.json")
if env.exists() and seed.is_file():
    raise SystemExit(0)
if env.exists() or seed.parent.exists():
    raise SystemExit("Incomplete setup. Restore matching .env and .local from backup.")
seed.parent.mkdir(mode=0o700)
values = {name: secrets.token_hex(24) for name in
          ("EAC_PASSWORD", "IDP_PASSWORD", "CACHE_PASSWORD", "ADMIN_PASSWORD", "PROBE_SECRET")}
app = dict(owner="admin", name="eac-probe", displayName="EAC local probe",
           organization="built-in", cert="cert-built-in", clientId="eac-probe",
           clientSecret=values["PROBE_SECRET"], grantTypes=["client_credentials"],
           expireInHours=1, tokenFormat="JWT", enableSignUp=False)
seed.write_text(json.dumps({"applications": [app]}))
# The non-root Casdoor image reads a single file mounted from a private directory.
seed.chmod(0o644)
with env.open("x") as output:
    for key, value in values.items():
        print(f"{key}={value}", file=output)
