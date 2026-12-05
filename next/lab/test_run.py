import subprocess
import sys
import unittest
from unittest.mock import patch

from run import main, sanitized_endpoint
from scenario import console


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


class ConsoleDiagnosticTest(unittest.TestCase):
    def test_failure_reports_action_and_redacted_stderr_only(self):
        key, password, token = "base64:fixture-key", b"fixture-password\n", b"a1" * 32
        stderr = b"denied\x1b\n" + key.encode() + b" " + password + token
        for action in ("owner:bootstrap", "token:create"):
            with self.subTest(action=action), patch("scenario.Path.read_text", return_value=f"APP_KEY={key}\n"), \
                    patch("scenario.subprocess.run", return_value=subprocess.CompletedProcess([], 1, b"private stdout", stderr)) as runner:
                with self.assertRaises(AssertionError) as raised:
                    console(action, password=password)
                self.assertEqual(str(raised.exception), f"{action} failed (exit 1): denied [redacted] [redacted] [redacted]")
                self.assertEqual(runner.call_args.args[0][:8], ("setpriv", "--reuid", "novapanel-web", "--regid", "novapanel-app",
                                                                "--clear-groups", "--no-new-privs", "novapanel"))
                self.assertEqual(runner.call_args.kwargs["input"], password)
                self.assertEqual(runner.call_args.kwargs["cwd"], "/var/lib/novapanel/app")
                self.assertEqual(runner.call_args.kwargs["umask"], 0o007)


if __name__ == "__main__":
    unittest.main()
