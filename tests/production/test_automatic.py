import unittest
from unittest.mock import Mock, patch

from automatic import claim, detect, witness
from switchover import handover


class AutomaticTests(unittest.TestCase):
    def test_restart_resets_confirmation(self):
        lab = Mock(ids={"db": "original"})
        lab.docker.side_effect = ["exited 0 no", "exited 0 no", "running 10 no"] + ["exited 0 no"] * 3
        with patch("automatic.time.sleep"):
            detect(lab, "db")
        self.assertEqual(lab.docker.call_count, 6)

    def test_control_outage(self):
        lab = Mock(ids={"db": "old"})
        lab.docker.side_effect = TimeoutError()
        with self.assertRaises(TimeoutError):
            detect(lab, "db")
        lab.sql.assert_not_called()

    def test_duplicate_domain(self):
        lab = Mock(remote=True, hosts=["db", "standby", "witness"])
        lab.docker.return_value = '["eac.domain=zone1"]'
        with self.assertRaisesRegex(RuntimeError, "domain"):
            witness(lab)
        lab.start.assert_not_called()

    def test_no_claim_or_failed_fence(self):
        for answers in [[""], ["OK", "different"]]:
            lab = Mock(ids={"db": "old", "witness": "observer"})
            lab.docker.side_effect = answers
            with self.assertRaises(RuntimeError):
                claim(lab, "db")
            self.assertEqual(lab.ids["db"], "old")

    def test_replica_lag(self):
        lab = Mock()
        lab.sql.return_value = "f"
        with patch("switchover.crash_and_fence"), self.assertRaises(RuntimeError):
            handover(lab, "0/110", True)
        self.assertEqual(lab.sql.call_count, 1)
