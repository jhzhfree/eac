import os
import unittest
from unittest.mock import Mock, patch

from lab import Lab, contexts
from switchover import handover


class LabTests(unittest.TestCase):
    def test_duplicate_context(self):
        with patch.dict(os.environ, LAB_DB="a", LAB_STANDBY="a"):
            with self.assertRaises(RuntimeError):
                contexts(["db", "standby"], True)

    def test_same_kernel(self):
        with patch.dict(os.environ, LAB_DB="a", LAB_STANDBY="b"):
            lab = Lab(["db", "standby"], True)
        lab.docker = Mock(side_effect=["one linux 8 17179869184", "boot", "two linux 8 17179869184", "boot"])
        with patch("lab.sp.check_output", return_value="ssh://lab"):
            with self.assertRaisesRegex(RuntimeError, "kernel"):
                lab.network()

    def test_no_promotion_without_fence_and_replay(self):
        for state in ["running 0 1 no", "exited 137 0 no", "exited 0 0 always", "exited 0 0 no"]:
            lab = Mock(ids={"db": "primary"})
            lab.docker.return_value = state
            lab.sql.return_value = "f"
            with self.assertRaises(RuntimeError):
                handover(lab, "0/100")
            self.assertNotIn("pg_promote", str(lab.sql.call_args_list))
