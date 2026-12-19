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
