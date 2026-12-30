# flake8: noqa

__all__ = [
    "ActionsApi",
    "AdminApi",
    "AgentsApi",
    "AnswersApi",
    "AssetRulesApi",
    "AssetsApi",
    "AssistantApi",
    "AuthApi",
    "ChatApi",
    "DocsApi",
    "GlossaryApi",
    "IngestionApi",
    "KnowledgeApi",
    "LandApi",
    "LineageApi",
    "McpApi",
    "MetricsApi",
    "ModelsApi",
    "NotificationsApi",
    "OwnersApi",
    "PagesApi",
    "PipelineToolsApi",
    "PipelinesApi",
    "PluginsApi",
    "ProductsApi",
    "QueryApi",
    "RolesApi",
    "RunsApi",
    "SearchApi",
    "ServiceAccountsApi",
    "SsoApi",
    "TasksApi",
    "TeamsApi",
    "UiApi",
    "UsersApi",
    "WorkloadIdentityApi",
]

import typing as _typing

if _typing.TYPE_CHECKING:
    # import apis into api package
    from marmot.generated.api.actions_api import ActionsApi
    from marmot.generated.api.admin_api import AdminApi
    from marmot.generated.api.agents_api import AgentsApi
    from marmot.generated.api.answers_api import AnswersApi
    from marmot.generated.api.asset_rules_api import AssetRulesApi
    from marmot.generated.api.assets_api import AssetsApi
    from marmot.generated.api.assistant_api import AssistantApi
    from marmot.generated.api.auth_api import AuthApi
    from marmot.generated.api.chat_api import ChatApi
    from marmot.generated.api.docs_api import DocsApi
    from marmot.generated.api.glossary_api import GlossaryApi
    from marmot.generated.api.ingestion_api import IngestionApi
    from marmot.generated.api.knowledge_api import KnowledgeApi
    from marmot.generated.api.land_api import LandApi
    from marmot.generated.api.lineage_api import LineageApi
    from marmot.generated.api.mcp_api import McpApi
    from marmot.generated.api.metrics_api import MetricsApi
    from marmot.generated.api.models_api import ModelsApi
    from marmot.generated.api.notifications_api import NotificationsApi
    from marmot.generated.api.owners_api import OwnersApi
    from marmot.generated.api.pages_api import PagesApi
    from marmot.generated.api.pipeline_tools_api import PipelineToolsApi
    from marmot.generated.api.pipelines_api import PipelinesApi
    from marmot.generated.api.plugins_api import PluginsApi
    from marmot.generated.api.products_api import ProductsApi
    from marmot.generated.api.query_api import QueryApi
    from marmot.generated.api.roles_api import RolesApi
    from marmot.generated.api.runs_api import RunsApi
    from marmot.generated.api.search_api import SearchApi
    from marmot.generated.api.service_accounts_api import ServiceAccountsApi
    from marmot.generated.api.sso_api import SsoApi
    from marmot.generated.api.tasks_api import TasksApi
    from marmot.generated.api.teams_api import TeamsApi
    from marmot.generated.api.ui_api import UiApi
    from marmot.generated.api.users_api import UsersApi
    from marmot.generated.api.workload_identity_api import WorkloadIdentityApi

else:
    from importlib import import_module

    _exports = {
        "ActionsApi": ".actions_api",
        "AdminApi": ".admin_api",
        "AgentsApi": ".agents_api",
        "AnswersApi": ".answers_api",
        "AssetRulesApi": ".asset_rules_api",
        "AssetsApi": ".assets_api",
        "AssistantApi": ".assistant_api",
        "AuthApi": ".auth_api",
        "ChatApi": ".chat_api",
        "DocsApi": ".docs_api",
        "GlossaryApi": ".glossary_api",
        "IngestionApi": ".ingestion_api",
        "KnowledgeApi": ".knowledge_api",
        "LandApi": ".land_api",
        "LineageApi": ".lineage_api",
        "McpApi": ".mcp_api",
        "MetricsApi": ".metrics_api",
        "ModelsApi": ".models_api",
        "NotificationsApi": ".notifications_api",
        "OwnersApi": ".owners_api",
        "PagesApi": ".pages_api",
        "PipelineToolsApi": ".pipeline_tools_api",
        "PipelinesApi": ".pipelines_api",
        "PluginsApi": ".plugins_api",
        "ProductsApi": ".products_api",
        "QueryApi": ".query_api",
        "RolesApi": ".roles_api",
        "RunsApi": ".runs_api",
        "SearchApi": ".search_api",
        "ServiceAccountsApi": ".service_accounts_api",
        "SsoApi": ".sso_api",
        "TasksApi": ".tasks_api",
        "TeamsApi": ".teams_api",
        "UiApi": ".ui_api",
        "UsersApi": ".users_api",
        "WorkloadIdentityApi": ".workload_identity_api",
    }

    def __getattr__(name: str) -> object:
        if (module_name := _exports.get(name)) is None:
            raise AttributeError(f"module {__name__!r} has no attribute {name!r}")
        value = getattr(import_module(module_name, __name__), name)
        globals()[name] = value
        return value

    def __dir__() -> list[str]:
        return sorted(globals().keys() | _exports.keys())
