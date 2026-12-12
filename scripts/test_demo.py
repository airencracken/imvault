# SPDX-License-Identifier: AGPL-3.0-or-later
"""Run the real demo in its own directory, including the browser form requests."""

from http.server import BaseHTTPRequestHandler, HTTPServer
import json
import os
from pathlib import Path
import re
import signal
import socket
import subprocess
import tempfile
import threading
import time
import unittest
from urllib.request import Request, urlopen


ROOT = Path(__file__).resolve().parents[1]


class DemoTest(unittest.TestCase):
    def test_occupied_port_leaves_demo_data_intact(self):
        class Busy(BaseHTTPRequestHandler):
            def do_GET(self):
                self.send_error(404)

            def log_message(self, *args):
                pass

        with HTTPServer(("127.0.0.1", 0), Busy) as server, tempfile.TemporaryDirectory(dir=ROOT) as directory:
            marker = Path(directory) / ".imvault-demo"
            marker.write_text("keep")
            env = dict(os.environ, PORT=str(server.server_port), IMVAULT_DEMO_DATA_DIR=directory)
            worker = threading.Thread(target=server.serve_forever, daemon=True)
            worker.start()
            try:
                run = subprocess.run(["bash", "scripts/demo.sh"], cwd=ROOT, env=env, timeout=10,
                                     capture_output=True, text=True)
            finally:
                server.shutdown()
                worker.join()
            self.assertNotEqual(run.returncode, 0)
            self.assertIn("already serving", run.stderr)
            self.assertEqual(marker.read_text(), "keep")

    def test_demo_seeds_the_shared_album_and_invitation(self):
        with socket.socket() as sock:
            sock.bind(("127.0.0.1", 0))
            port = sock.getsockname()[1]
        with tempfile.TemporaryDirectory(dir=ROOT, prefix=".test-demo-") as directory:
            env = {k: v for k, v in os.environ.items() if not k.startswith("IMVAULT_")}
            env.update(IMVAULT_DEMO_DATA_DIR=str(Path(directory) / "data"),
                       PORT=str(port), PASSWORD="demo plus+percent%&equals=")
            log = Path(directory) / "progress"
            with log.open("w") as output:
                proc = subprocess.Popen(["bash", "scripts/demo.sh"], cwd=ROOT, env=env,
                                        stdout=output, stderr=subprocess.STDOUT, start_new_session=True)
                try:
                    deadline = time.monotonic() + 120
                    while time.monotonic() < deadline and proc.poll() is None:
                        text = log.read_text()
                        if "Press Ctrl-C to stop" in text:
                            break
                        time.sleep(.2)
                    else:
                        # Never print the demo credentials or bearer token in a failing test.
                        progress = log.read_text().split("Imvault is running")[0]
                        self.fail("Demo did not start. " + progress[-450:])
                    self.assertTrue(re.search(r"Invitation +inv_[a-z0-9]+_[a-z0-9]+", text))
                    token = re.search(r"API key +(imv_[a-z0-9]+_[a-z0-9]+)", text)
                    self.assertIsNotNone(token)

                    def read(path):
                        url = f"http://127.0.0.1:{port}/api/v1/{path}"
                        headers = {"Authorization": "Bearer " + token[1]}
                        with urlopen(Request(url, headers=headers), timeout=5) as response:
                            return json.load(response)

                    self.assertEqual(len(read("albums/summer")["files"]), 2)
                    self.assertTrue(read("moments?mode=uploads")["moments"])
                finally:
                    if proc.poll() is None:
                        os.killpg(proc.pid, signal.SIGTERM)
                        proc.wait(timeout=10)


if __name__ == "__main__":
    unittest.main()
