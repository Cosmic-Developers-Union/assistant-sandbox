# SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

"""Shared Firefox preview probe for isolated guests."""

import json
import shlex


BROWSER_TITLE = "Sandbox Platform Preview"
BROWSER_TIMEOUT_SECONDS = 150
BROWSER_COMMAND_TIMEOUT_MS = (BROWSER_TIMEOUT_SECONDS + 5) * 1000
PREVIEW_SERVER_SCRIPT = f"""
printf '%s' '<title>{BROWSER_TITLE}</title><p>preview-ready</p>' > /tmp/index.html
python3 -m http.server --bind 127.0.0.1 --directory /tmp 8080 >/tmp/http-check.log 2>&1 &
"""

_GUEST_PROBE = r'''
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import time

timeout = int(sys.argv[1])
title_pattern = sys.argv[2]
profile = Path(tempfile.mkdtemp(prefix='browser-check-'))
# Keep first-run UI and speculative processes out of the single-page test.
(profile / 'user.js').write_text("""
user_pref("browser.shell.checkDefaultBrowser", false);
user_pref("browser.aboutwelcome.enabled", false);
user_pref("browser.startup.homepage_override.mstone", "ignore");
user_pref("browser.newtab.preload", false);
user_pref("dom.ipc.processPrelaunch.enabled", false);
user_pref("browser.region.network.url", "");
user_pref("network.connectivity-service.enabled", false);
user_pref("services.settings.server", "data:,#remote-settings-dummy/v1");
user_pref("app.normandy.enabled", false);
""")
log_path = Path('/tmp/firefox-check.log')
with log_path.open('wb') as log:
    started = time.monotonic()
    # Firefox ESR requires this opt-in to override the Remote Settings URL.
    browser = subprocess.Popen([
        'firefox-esr', '--no-remote', '--profile', str(profile), 'http://127.0.0.1:8080/?browser=firefox',
    ], stdin=subprocess.DEVNULL, stdout=log, stderr=subprocess.STDOUT,
       env=os.environ | {'MOZ_REMOTE_SETTINGS_DEVTOOLS': '1'})

deadline = started + timeout
while (remaining := deadline - time.monotonic()) > 0 and browser.poll() is None:
    try:
        window = subprocess.run([
            'xdotool', 'search', '--sync', '--onlyvisible', '--limit', '1', '--name', title_pattern,
            'getwindowname',
        ], stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, text=True, timeout=min(remaining, 5))
    except subprocess.TimeoutExpired:
        continue
    elapsed = time.monotonic() - started
    if window.returncode == 0 and title_pattern in window.stdout and elapsed < timeout:
        print(json.dumps({'title': window.stdout.strip(), 'seconds': elapsed}))
        break
    time.sleep(min(0.1, max(0, deadline - time.monotonic())))
else:
    status = browser.poll()
    print(f'Firefox did not show the preview within {timeout}s (process exit: {status}).', file=sys.stderr)
    for path in (log_path, Path('/tmp/http-check.log')):
        with path.open('rb') as log:
            log.seek(max(0, path.stat().st_size - 4096))
            print(f'{path.name}:\n{log.read().decode(errors="replace")}', file=sys.stderr)
    try:
        processes = subprocess.run([
            'ps', '-o', 'pid,stat,time,etime,args', '-p', str(browser.pid), '--ppid', str(browser.pid),
        ], capture_output=True, text=True, timeout=2)
        print(processes.stdout, file=sys.stderr)
    except subprocess.TimeoutExpired:
        pass
    sys.exit(1)
'''


def browser_preview_script():
    return f"python3 - {BROWSER_TIMEOUT_SECONDS} {shlex.quote(BROWSER_TITLE)} <<'PY'\n{_GUEST_PROBE}PY\n"


def preview_ready_seconds(stdout):
    ready = json.loads(stdout)
    assert BROWSER_TITLE in ready["title"] and 0 <= ready["seconds"] < BROWSER_TIMEOUT_SECONDS, ready
    return ready["seconds"]
