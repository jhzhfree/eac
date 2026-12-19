import subprocess as sp
import unittest
from unittest.mock import Mock, patch

from election import choose, elect


class ElectionTests(unittest.TestCase):
    def test_watermark_and_tie(self):
        self.assertEqual(choose({"a": 80, "b": 91}, 90), "b")
        self.assertEqual(choose({"b": 91, "a": 91}, 91), "b")
        for positions in ({}, {"a": 89}):
            with self.assertRaises(RuntimeError):
                choose(positions, 90)

    def test_minority_cannot_fence(self):
        for votes in (["OK", "", ""], [sp.TimeoutExpired("docker", 5), "", "OK"]):
            lab = Mock(ids={"db": "old", "b": "new", "vote0": "v0", "vote1": "v1", "vote2": "v2"})
            lab.docker.side_effect = votes
            with patch("election.discard") as discard, self.assertRaisesRegex(RuntimeError, "majority"):
                elect(lab, "db", "b")
            discard.assert_not_called()

    def test_duplicate_voter(self):
        lab = Mock(ids={"db": "old", "b": "new", "vote0": "v0", "vote1": "v1", "vote2": "v1"})
        with self.assertRaisesRegex(RuntimeError, "duplicate"):
            elect(lab, "db", "b")
        lab.docker.assert_not_called()

    def test_majority_needs_fence(self):
        lab = Mock(ids={"db": "old", "b": "new", "vote0": "v0", "vote1": "v1", "vote2": "v2"})
        lab.docker.side_effect = ["OK", "", "OK", "wrong"]
        with self.assertRaisesRegex(RuntimeError, "old primary"):
            elect(lab, "db", "b")
        self.assertEqual(lab.ids["db"], "old")
