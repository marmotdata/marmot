"""Smoke test against a real Marmot, skipped unless MARMOT_E2E_TARGET names an env file.

The env file is the one the end-to-end suite writes (test/e2e/README.md, Targets):
``MARMOT_URL`` and ``MARMOT_API_KEY``. The steps run in file order and share one
client and the names they create; a step whose input an earlier step failed to
make fails rather than skips. ``tests/conftest.py`` clears the ambient MARMOT_*
variables, so the target is read only from that file.
"""

from __future__ import annotations

import contextlib
import os
import random
import time
from pathlib import Path
from typing import Any

import pytest

from marmot import (
    AssetsApi,
    AuthenticatedApiClient,
    LineageApi,
    NotFoundError,
    PipelinesApi,
    RunsApi,
    SearchApi,
    UsersApi,
)
from marmot.generated.models import (
    BatchCreateRequest,
    CompleteRunRequest,
    CreateAssetRequest,
    LineageEdge,
    RunCreateAssetRequest,
    RunStatus,
    StartRunRequest,
)

TARGET = os.environ.get("MARMOT_E2E_TARGET", "")

pytestmark = pytest.mark.skipif(
    not TARGET,
    reason="MARMOT_E2E_TARGET is not set; the smoke test runs only against a real Marmot",
)


def _read_env(path: str) -> dict[str, str]:
    env: dict[str, str] = {}
    for raw in Path(path).read_text().splitlines():
        line = raw.strip()
        if line and not line.startswith("#") and "=" in line:
            key, value = line.split("=", 1)
            env[key] = value
    return env


class _State:
    """What the steps make, shared in file order."""

    def __init__(self) -> None:
        self.env = _read_env(TARGET) if TARGET else {}
        word = f"sdkpy{int(time.time() * 1000):x}{random.randrange(10**6)}"  # noqa: S311 - a unique name, not a secret
        self.word = word
        self.table = f"{word}_orders"
        # The second asset's name shares no word with the first, so a search for the first
        # must leave it out.
        self.dash = f"sdkpyrev{int(time.time() * 1000):x}{random.randrange(10**6)}_revenue"  # noqa: S311
        self.table_mrn = f"mrn://asset/table/postgresql/{self.table}"
        self.dash_mrn = f"mrn://asset/dashboard/metabase/{self.dash}"
        self.pipeline = f"{word}-pipeline"
        self.batch_mrns = [
            f"mrn://asset/table/postgresql/{word}_b1",
            f"mrn://asset/topic/kafka/{word}_b2",
        ]
        self.table_id = ""
        self.dash_id = ""
        self.edge_id = ""
        self.pipeline_made = False


@pytest.fixture(scope="module")
def state() -> Any:
    s = _State()
    yield s
    # Best effort, for a run that stopped half way; the delete step asserts the same calls.
    client = AuthenticatedApiClient.connect(
        host=s.env["MARMOT_URL"], api_key=s.env.get("MARMOT_API_KEY")
    )
    for asset_id in (s.table_id, s.dash_id):
        if asset_id:
            with contextlib.suppress(NotFoundError):
                AssetsApi(client).delete_assets_id_sync(id=asset_id)
    if s.pipeline_made:
        with contextlib.suppress(NotFoundError):
            PipelinesApi(client).delete_pipelines_pipeline_name_sync(pipeline_name=s.pipeline)


@pytest.fixture
def client(state: _State) -> AuthenticatedApiClient:
    return AuthenticatedApiClient.connect(
        host=state.env["MARMOT_URL"],
        api_key=state.env.get("MARMOT_API_KEY") or None,
        token=state.env.get("MARMOT_TOKEN") or None,
    )


def _need(value: str, what: str) -> None:
    if not value:
        pytest.fail(f"an earlier step did not make {what}")


def test_authenticate(state: _State, client: AuthenticatedApiClient) -> None:
    me = UsersApi(client).get_users_me_sync()
    assert me.id
    if state.env.get("MARMOT_ADMIN_USER"):
        assert me.username == state.env["MARMOT_ADMIN_USER"]


def test_create(state: _State, client: AuthenticatedApiClient) -> None:
    asset = AssetsApi(client).post_assets_sync(
        create_asset_request=CreateAssetRequest(
            name=state.table,
            type="Table",
            providers=["PostgreSQL"],
            description=f"Orders for {state.word}",
            tags=[f"{state.word}-gold"],
        )
    )
    state.table_id = asset.id or ""
    assert asset.id
    assert (asset.name, asset.type, asset.mrn, asset.providers, asset.tags) == (
        state.table,
        "Table",
        state.table_mrn,
        ["PostgreSQL"],
        [f"{state.word}-gold"],
    )
    # The second asset, the lineage target, exists before the search so the search has
    # something it must leave out.
    dash = AssetsApi(client).post_assets_sync(
        create_asset_request=CreateAssetRequest(
            name=state.dash, type="Dashboard", providers=["Metabase"]
        )
    )
    state.dash_id = dash.id or ""
    assert dash.id
    assert dash.mrn == state.dash_mrn


def test_read(state: _State, client: AuthenticatedApiClient) -> None:
    _need(state.table_id, "the asset")
    asset = AssetsApi(client).get_assets_id_sync(id=state.table_id)
    assert (asset.id, asset.name, asset.mrn, asset.description, asset.tags) == (
        state.table_id,
        state.table,
        state.table_mrn,
        f"Orders for {state.word}",
        [f"{state.word}-gold"],
    )


def test_search(state: _State, client: AuthenticatedApiClient) -> None:
    _need(state.table_id, "the asset")
    res = SearchApi(client).get_search_sync(q=state.table, types=["asset"])
    got = [(r.type.value if r.type else None, r.id, r.name) for r in res.results or []]
    assert got == [("asset", state.table_id, state.table)]


def test_lineage(state: _State, client: AuthenticatedApiClient) -> None:
    _need(state.table_id, "the asset")
    _need(state.dash_id, "the second asset")
    edge = LineageApi(client).post_lineage_direct_sync(
        lineage_edge=LineageEdge(source=state.table_mrn, target=state.dash_mrn, type="DIRECT")
    )
    state.edge_id = edge.id or ""
    assert edge.id
    assert (edge.source, edge.target, edge.type) == (state.table_mrn, state.dash_mrn, "DIRECT")

    graph = LineageApi(client).get_lineage_assets_id_sync(id=state.table_id, direction="downstream")
    edges = [(e.id, e.source, e.target, e.type) for e in graph.edges or []]
    nodes = sorted((n.id, n.depth) for n in graph.nodes or [])
    assert edges == [(state.edge_id, state.table_mrn, state.dash_mrn, "DIRECT")]
    assert nodes == [(state.dash_mrn, 1), (state.table_mrn, 0)]


def test_batch(state: _State, client: AuthenticatedApiClient) -> None:
    runs = RunsApi(client)
    run = runs.post_runs_start_sync(
        start_run_request=StartRunRequest(
            pipeline_name=state.pipeline, source_name="sdk-python", config={}
        )
    )
    state.pipeline_made = True
    assert run.run_id
    assert (run.status, run.pipeline_name) == (RunStatus.StatusRunning, state.pipeline)
    batch = runs.post_runs_assets_batch_sync(
        batch_create_request=BatchCreateRequest(
            pipeline_name=state.pipeline,
            source_name="sdk-python",
            run_id=run.run_id,
            assets=[
                RunCreateAssetRequest(
                    name=f"{state.word}_b1",
                    mrn=state.batch_mrns[0],
                    type="Table",
                    providers=["PostgreSQL"],
                ),
                RunCreateAssetRequest(name=f"{state.word}_b2", type="Topic", providers=["Kafka"]),
            ],
        )
    )
    got = [(r.mrn, r.status, r.error) for r in batch.assets or []]
    assert got == [(state.batch_mrns[0], "created", None), (state.batch_mrns[1], "created", None)]
    runs.post_runs_complete_sync(
        complete_run_request=CompleteRunRequest(run_id=run.run_id, status=RunStatus.StatusCompleted)
    )
    assets = AssetsApi(client)
    for i, mrn in enumerate(state.batch_mrns, start=1):
        ref = assets.get_mrn_resolve_sync(mrn=mrn)
        asset = assets.get_assets_id_sync(id=ref.id)
        assert (asset.name, asset.mrn) == (f"{state.word}_b{i}", mrn)


def test_delete(state: _State, client: AuthenticatedApiClient) -> None:
    _need(state.table_id, "the asset")
    _need(state.dash_id, "the second asset")
    _need(state.edge_id, "the edge")
    assets = AssetsApi(client)
    for asset_id in (state.table_id, state.dash_id):
        assets.delete_assets_id_sync(id=asset_id)
        with pytest.raises(NotFoundError):
            assets.get_assets_id_sync(id=asset_id)
    state.table_id = state.dash_id = ""
    with pytest.raises(NotFoundError):
        LineageApi(client).get_lineage_direct_id_sync(id=state.edge_id)

    if not state.pipeline_made:
        pytest.fail("the batch step made no pipeline to delete")
    res = PipelinesApi(client).delete_pipelines_pipeline_name_sync(pipeline_name=state.pipeline)
    state.pipeline_made = False
    assert (res.assets_deleted, sorted(res.deleted_entity_mrns or [])) == (2, state.batch_mrns)
    for mrn in state.batch_mrns:
        with pytest.raises(NotFoundError):
            assets.get_mrn_resolve_sync(mrn=mrn)
