"""The catalog the integrations read, against answers of the generated client."""

from __future__ import annotations

import asyncio
from typing import Any

import pytest

from marmot.errors import NotFoundError
from marmot.generated import Asset, AssetResponse
from marmot.integrations.catalog import MarmotCatalog


class Assets:
    async def get_assets_id(self, **_: Any) -> AssetResponse:
        found = AssetResponse.from_dict(
            {
                "id": "1",
                "name": "orders",
                "metadata": {"rows": 9007199254740993},
                "mrn_parts": {"name": "orders"},
                "joins": [{"to": "shop.customers"}],
            }
        )
        assert found is not None
        return found

    async def get_assets_lookup(self, **asked: Any) -> AssetResponse:
        if asked["name"] == "gone":
            raise NotFoundError("not found")
        return await self.get_assets_id()


@pytest.fixture
def catalog() -> MarmotCatalog:
    c = MarmotCatalog.__new__(MarmotCatalog)
    c._assets = Assets()  # type: ignore[assignment]
    return c


def test_one_asset_is_an_asset(catalog: MarmotCatalog) -> None:
    for found in (
        asyncio.run(catalog.aget_asset("1")),
        asyncio.run(catalog.alookup_asset(asset_type="Table", service="s", name="orders")),
    ):
        assert isinstance(found, Asset)
        assert found.id == "1"
        assert found.metadata == {"rows": 9007199254740993}
        assert found.mrn_parts is not None
        assert found.mrn_parts.name == "orders"


def test_an_asset_that_is_not_there(catalog: MarmotCatalog) -> None:
    missing = catalog.alookup_asset(asset_type="Table", service="s", name="gone")
    assert asyncio.run(missing) is None
