import os
from unittest import TestCase, main

from assistant_sandbox import Runtime


class RuntimeTest(TestCase):
    def test_parallel_session(self):
        with Runtime(os.environ["ASSISTANT_SANDBOX_BUNDLE"]).create() as session:
            slow = session.exec("printf ready; sleep 30")
            self.assertEqual(slow.next(timeout=5).data, b"ready")
            fast = session.exec("printf fast; printf '\\000\\377' >&2; exit 7")
            output = {"stdout": b"", "stderr": b""}
            while True:
                event = fast.next(timeout=5)
                if event.type == "finished":
                    self.assertEqual(event.outcome.code, 7)
                    break
                output[event.stream] += event.data
            self.assertEqual(output, {"stdout": b"fast", "stderr": b"\x00\xff"})
            session.cancel(slow.id)
            self.assertEqual(slow.next(timeout=5).outcome.type, "cancelled")

    def test_stateful_shell_and_desktop(self):
        with Runtime(os.environ["ASSISTANT_SANDBOX_BUNDLE"]).create() as sandbox:
            with sandbox.open_shell() as shell:
                self.assertEqual(list(shell.run("cd /tmp; export STATE=python"))[-1].outcome.code, 0)
                events = list(shell.run("printf '%s %s' \"$PWD\" \"$STATE\""))
                self.assertEqual(b"".join(event.data for event in events if event.type == "output"), b"/tmp python")
            desktop = sandbox.desktop()
            try:
                self.assertTrue(desktop.frame().startswith(b"\x89PNG\r\n\x1a\n"))
            finally:
                desktop.close()


if __name__ == "__main__":
    main()
