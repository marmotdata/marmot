"""An SDK error carries the code the server answered with."""

from __future__ import annotations

import json
import threading
from http.server import BaseHTTPRequestHandler, HTTPServer
from typing import TYPE_CHECKING

import pytest

from marmot import AuthenticatedApiClient, MarmotError, PipelineToolsApi
from marmot.errors import AuthError, ServerError

if TYPE_CHECKING:
    from collections.abc import Iterator

ANSWERS = {
    "loading": (503, json.dumps({"error": "Plugins are still loading", "code": "starting"})),
    "elsewhere": (409, json.dumps({"error": "It runs elsewhere", "code": "not_eligible"})),
    "refused": (401, json.dumps({"error": "Unauthorized"})),
    "proxy": (502, "<html>"),
}


class _Handler(BaseHTTPRequestHandler):
    def do_GET(self) -> None:
        status, body = ANSWERS[self.path.rsplit("/", 1)[-1]]
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body.encode())

    def log_message(self, format: str, *args: object) -> None:
        """Keep the test output quiet."""


@pytest.fixture
def host() -> Iterator[str]:
    server = HTTPServer(("127.0.0.1", 0), _Handler)
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    yield f"http://127.0.0.1:{server.server_port}"
    server.shutdown()
    server.server_close()
    thread.join()


@pytest.mark.parametrize(
    ("pipeline", "error", "code"),
    [
        ("loading", ServerError, "starting"),
        ("elsewhere", MarmotError, "not_eligible"),
        ("refused", AuthError, None),
        ("proxy", ServerError, None),
    ],
)
def test_error_code(host: str, pipeline: str, error: type[MarmotError], code: str | None) -> None:
    tools = PipelineToolsApi(AuthenticatedApiClient.connect(host=host, api_key="k"))
    with pytest.raises(error) as caught:
        tools.get_pipeline_tools_sync(pipeline=pipeline)
    assert caught.value.code == code
    assert caught.value.status_code == ANSWERS[pipeline][0]
