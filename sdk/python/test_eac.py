import os
import unittest
from eac import Client, Error


class Tests(unittest.TestCase):
    def test_config(self) -> None:
        with self.assertRaises(Error):
            Client("http://example.com", "ok", "test")

    @unittest.skipUnless(os.getenv("SDK_SERVICE"), "run make enterprise-sdk")
    def test_live(self) -> None:
        for protocol in ("rest", "mcp"):
            origin = "http://127.0.0.1:19090"
            service = os.environ["SDK_SERVICE"]
            client = Client(origin, service, os.environ["SDK_TOKEN"])
            args = {"title": "Network support", "key": os.environ["SDK_KEY"]}
            result = client.call(protocol, "create", args)
            self.assertEqual(result["invocationId"], os.environ["SDK_ID"])
            self.assertGreater(result["ticketId"], 0)
            with self.assertRaisesRegex(Error, "IDEMPOTENCY_CONFLICT"):
                client.call(protocol, "create", dict(args, title="changed"))
            with self.assertRaises(Error):
                Client(origin, service, "invalid").call(protocol, "list", {})
            with self.assertRaisesRegex(Error, "TRANSPORT_ERROR"):
                Client(origin, service, os.environ["SDK_TOKEN"], 1e-9).call(protocol, "list", {})

if __name__ == "__main__":
    unittest.main()
