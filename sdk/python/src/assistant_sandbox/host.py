# SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

"""Client for resources owned by a running local sandbox Host."""
from __future__ import annotations

from dataclasses import asdict
import json
import re
from urllib.error import HTTPError
from urllib.request import HTTPRedirectHandler, ProxyHandler, Request, build_opener

from .runtime import DesktopAction, Options, SandboxError


class _DirectHost(HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


class Host:
    def __init__(self, url: str, token: str) -> None:
        if not re.fullmatch(r"http://127\.0\.0\.1:[0-9]{1,5}/?", url) or not token:
            raise ValueError("a local sandbox Host URL and token are required")
        self.url = url.rstrip("/")
        self._token = token
        self._opener = build_opener(ProxyHandler({}), _DirectHost())

    def list(self) -> list[dict]:
        return self._json("GET", "/v1/sandboxes")

    def create(self, options: Options | None = None) -> HostSandbox:
        config = {name: value for name, value in asdict(options or Options()).items() if value is not None}
        return HostSandbox(self, self._json("POST", "/v1/sandboxes", config)["id"])

    def attach(self, sandbox_id: str) -> HostSandbox:
        guest = HostSandbox(self, sandbox_id)
        guest.info()
        return guest

    def _request(self, method, path, value=None):
        headers = {"Authorization": f"Bearer {self._token}", "Content-Type": "application/json"}
        request = Request(self.url + path, headers=headers, method=method,
                          data=None if value is None else json.dumps(value).encode())
        try:
            return self._opener.open(request, timeout=330)
        except HTTPError as error:
            with error:
                detail = error.read(4096).decode(errors="replace").strip()
            raise SandboxError(f"sandbox Host returned {error.code}: {detail}") from error

    def _json(self, method, path, value=None):
        with self._request(method, path, value) as response:
            data = response.read()
        return json.loads(data) if data else None


class HostSandbox:
    def __init__(self, host: Host, sandbox_id: str) -> None:
        if not re.fullmatch(r"[0-9a-f]{32}", sandbox_id):
            raise ValueError("invalid sandbox ID")
        self.id = sandbox_id
        self._host = host
        self._path = f"/v1/sandboxes/{sandbox_id}"

    def info(self) -> dict:
        return self._host._json("GET", self._path)

    def destroy(self) -> None:
        self._host._json("DELETE", self._path)

    def open_shell(self) -> int:
        return self._host._json("POST", self._path + "/shells")["id"]

    def close_shell(self, shell: int) -> None:
        self._host._json("DELETE", self._path + f"/shells/{int(shell)}")

    def run(self, script: str, *, shell: int | None = None, timeout_ms: int | None = None) -> int:
        path = self._path if shell is None else self._path + f"/shells/{int(shell)}"
        config = {"script": script}
        if timeout_ms is not None:
            config["timeout_ms"] = timeout_ms
        return self._host._json("POST", path + "/runs", config)["id"]

    def events(self, run: int, *, after: int = 0):
        with self._host._request("GET", self._path + f"/runs/{int(run)}/events?after={int(after)}") as response:
            for line in response:
                yield json.loads(line)

    def cancel(self, run: int) -> None:
        self._host._json("POST", self._path + f"/runs/{int(run)}/cancel")

    def desktop_url(self) -> str:
        return self._host.url + self._host._json("POST", self._path + "/desktop/view")["url"]

    def desktop_frame(self, actions: list[DesktopAction] | None = None) -> bytes:
        with self._host._request("POST", self._path + "/desktop/frames", actions or []) as response:
            return response.read()
