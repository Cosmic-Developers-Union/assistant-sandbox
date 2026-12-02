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


if __name__ == "__main__":
    main()
