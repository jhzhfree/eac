"""Start four independent clusters. Never copy a live identity data set."""
import os
import subprocess as sp

from lab import Lab, POSTGRES

with Lab(["db", "identity", "target", "idtarget"], False) as lab:
    lab.network()
    for role in lab.hosts:
        lab.start(role, POSTGRES, env={"POSTGRES_PASSWORD": lab.password})
        lab.wait_db(role)
    lab.docker("db", "cp", ".pilot/eac4", lab.ids["db"] + ":/tmp/eac")
    sp.run(["sh", "tests/production/recovery.sh"], check=True, env={
        **os.environ, "DOCKER_CONTEXT": "default", "P4_CONTAINER": lab.ids["db"],
        "P4_IDENTITY_CONTAINER": lab.ids["identity"], "P4_TARGET": lab.ids["target"],
        "P4_IDENTITY_TARGET": lab.ids["idtarget"],
    })
