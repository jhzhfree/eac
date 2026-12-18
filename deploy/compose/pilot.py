"""Provision development identities once, keeping the existing probe and database."""
import json
import os
from pathlib import Path
from secrets import token_hex

os.chdir(Path(__file__).resolve().parent)
os.umask(0o077)
env = Path(".env")
data = dict(line.split("=", 1) for line in env.read_text().splitlines() if "=" in line)
keys = ["STORAGE","TICKET_PASSWORD", "ACCOUNT_A", "ACCOUNT_B", "WEB_SECRET",
        "AUTHOR", "REVIEWER", "OPERATOR", "AUDITOR", "USER", "CLIENT_A", "CLIENT_B"]
with env.open("a") as file:
    for key in keys:
        name = "PILOT_" + key
        if name not in data:
            data[name] = token_hex(24)
            print(name + "=" + data[name], file=file)
seed = Path(".local/init_data.json")
config = json.loads(seed.read_text())
for name, key in [("pilot-web", "WEB_SECRET"), ("pilot-a", "CLIENT_A"), ("pilot-b", "CLIENT_B")]:
    if any(app["name"] == name for app in config["applications"]):
        continue
    app = dict(config["applications"][0], name=name, clientId=name, displayName=name,
               clientSecret=data["PILOT_" + key])
    if name == "pilot-web":
        app.update(grantTypes=["authorization_code"], enablePassword=True,
                   redirectUris=["http://127.0.0.1:19090/auth/callback"],
                   signinMethods=[dict(name="Password", displayName="Password", rule="All")])
    config["applications"].append(app)
seed.write_text(json.dumps(config))
if "PILOT_USERS" not in data:
    with env.open("a") as file:
        print("PILOT_USERS='{}'", file=file)
