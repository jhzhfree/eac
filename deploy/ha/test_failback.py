"""Policy checks without a running cluster."""
import unittest

from failback import ready


class FailbackTest(unittest.TestCase):
    def setUp(self):
        self.replica = dict(name="a", state="streaming", role="sync_standby", lag=0, timeline=3)
        self.primary = dict(name="b", state="running", role="leader", timeline=3)
        self.cluster = {"members": [self.primary, self.replica]}

    def test_stable(self):
        self.assertTrue(ready(self.cluster, "a", "b"))
        self.assertFalse(ready(self.cluster, "b", "a"))

    def test_three_nodes(self):
        members = {"a", "b", "c"}
        for leader, other in (("b", "c"), ("c", "b")):
            nodes = [dict(self.primary, name=leader), self.replica]
            cluster = {"members": nodes}
            self.assertFalse(ready(cluster, "a", leader, members))
            nodes.append(dict(self.replica, name=other))
            self.assertTrue(ready(cluster, "a", leader, members))
            nodes[-1]["lag"] = 1
            self.assertFalse(ready(cluster, "a", leader, members))

    def test_reject_unsafe(self):
        for field, value in [
            ("lag", 1), ("lag", "unknown"), ("state", "stopped"),
            ("role", "replica"), ("timeline", 2), ("tags", {"nofailover": True}),
        ]:
            with self.subTest(field=field, value=value):
                standby = {**self.replica, field: value}
                self.assertFalse(ready({"members": [standby, self.primary]}, "a", "b"))
        for field in ("pause", "scheduled_switchover"):
            self.assertFalse(ready({**self.cluster, field: True}, "a", "b"))
        self.assertFalse(ready({"members": [self.replica]}, "a", "b"))
