"""Policy checks without a running cluster."""
import unittest

from unittest.mock import patch

from failback import reachable, ready


class FailbackTest(unittest.TestCase):
    def setUp(self):
        self.replica = dict(name="a", state="streaming", role="sync_standby", lag=0, timeline=3)
        self.primary = dict(name="b", state="running", role="leader", timeline=3)
        self.cluster = {"members": [self.primary, self.replica]}

    @patch("failback.client.open")
    def test_direct_roles(self, request):
        response = request.return_value.__enter__.return_value
        response.status = 200
        self.assertTrue(reachable({"a", "b", "c"}, "b"))
        self.assertEqual([call.args[0] for call in request.call_args_list],
                         ["http://a:8008/synchronous", "http://b:8008/primary",
                          "http://c:8008/synchronous"])
        response.status = 503
        self.assertFalse(reachable({"a", "b", "c"}, "b"))
        request.side_effect = TimeoutError()
        with self.assertRaises(TimeoutError):
            reachable({"a", "b", "c"}, "b")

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
