export type * from "./_models.js";
export type { AuthScheme, Credential, ResolveOptions } from "./auth/index.js";
export { resolve } from "./auth/index.js";
export { GCPWorkloadIdentitySource } from "./auth/workload/gcp.js";
export { GitHubActionsSource } from "./auth/workload/github.js";
export type {
  SubjectToken,
  WorkloadIdentitySource,
} from "./auth/workload/index.js";
export { KubernetesServiceAccountSource } from "./auth/workload/kubernetes.js";
export { Client, type ClientOptions, type ConnectOptions, connect } from "./client.js";
export {
  AuthError,
  isNotFound,
  isRateLimit,
  MarmotError,
  NotFoundError,
  RateLimitError,
  ServerError,
  ValidationError,
} from "./errors.js";
export type { ListActionsOptions } from "./resources/actions.js";
export type { RecordAgentRunArgs, ToolCallInput } from "./resources/agent_runs.js";
export type { CreateAPIKeyArgs } from "./resources/api_keys.js";
export type { LookupArgs, SearchAssetsOptions } from "./resources/assets.js";
export type {
  CreateTermArgs,
  GlossaryListOptions,
  GlossarySearchOptions,
  UpdateTermArgs,
} from "./resources/glossary.js";
export type {
  EdgeInput,
  LineageGetOptions,
  LineageWriteArgs,
} from "./resources/lineage.js";
export type { TopAssetsArgs } from "./resources/metrics.js";
export type { ListPipelineToolsOptions, SetPipelineToolsArgs } from "./resources/pipeline_tools.js";
export type { ListEntitiesOptions, ListRunsOptions, ListRunsResponse } from "./resources/runs.js";
export type { SearchOptions } from "./resources/search.js";
export type { ListUsersOptions } from "./resources/users.js";

export const VERSION = "0.2.0";
