import subprocess
import sys
import unittest
from unittest.mock import patch

from run import main, sanitized_endpoint


class EngineAuthorizationTest(unittest.TestCase):
    def test_endpoint_redacts_ssh_identity_and_refuses_passwords(self):
        self.assertEqual(sanitized_endpoint("ssh://operator@[2001:db8::1]:22"), "ssh://[2001:db8::1]:22")
        self.assertEqual(sanitized_endpoint("npipe:////./pipe/dockerDesktopLinuxEngine"), "npipe:////./pipe/dockerDesktopLinuxEngine")
        with self.assertRaises(ValueError):
            sanitized_endpoint("ssh://operator:password@engine.example")
        with self.assertRaises(ValueError):
            sanitized_endpoint("tcp://engine.example?token=secret")

    def test_authorization_mismatch_never_contacts_engine(self):
        args = ["run.py", "--context", "lab", "--authorize-endpoint", "ssh://wrong.example", "--commit", "a" * 40]
        inspect = subprocess.CompletedProcess([], 0, b'[{"Endpoints":{"docker":{"Host":"ssh://private@lab.example"}}}]', b"")
        with patch.object(sys, "argv", args), patch("run.subprocess.run", return_value=inspect) as runner:
            with self.assertRaises(SystemExit):
                main()
            self.assertEqual(runner.call_count, 1)
            self.assertEqual(runner.call_args.args[0], ("docker", "--context", "lab", "context", "inspect", "lab"))


if __name__ == "__main__":
    unittest.main()
