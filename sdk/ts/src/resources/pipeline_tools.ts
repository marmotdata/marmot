import type { Transport } from "../_http.js";
import type {
  LocalRunnerState,
  PipelineTools,
  PipelineToolsList,
  PipelineTriggerSettings,
} from "../_models.js";
import { API_PREFIX } from "./index.js";

export interface ListPipelineToolsOptions {
  search?: string;
  limit?: number;
  offset?: number;
}

export interface SetPipelineToolsArgs {
  /** The tools that are on afterwards. Any other is switched off. */
  tools: string[];
  /** The triggers that are on afterwards, by name. */
  triggers?: Record<string, PipelineTriggerSettings>;
}

/** Which tools and triggers of its plugin each pipeline has switched on. */
export class PipelineToolsResource {
  constructor(private readonly transport: Transport) {}

  async list(opts: ListPipelineToolsOptions = {}): Promise<PipelineToolsList> {
    return this.transport.get<PipelineToolsList>(`${API_PREFIX}/pipeline-tools`, { ...opts });
  }

  async get(pipelineId: string): Promise<PipelineTools> {
    return this.transport.get<PipelineTools>(
      `${API_PREFIX}/pipeline-tools/${encodeURIComponent(pipelineId)}`,
    );
  }

  async set(pipelineId: string, args: SetPipelineToolsArgs): Promise<PipelineTools> {
    return this.transport.put<PipelineTools>(
      `${API_PREFIX}/pipeline-tools/${encodeURIComponent(pipelineId)}`,
      { tools: args.tools, triggers: args.triggers ?? {} },
    );
  }

  /** What the process that runs tools for Marmot is doing. */
  async localRunner(): Promise<LocalRunnerState> {
    return this.transport.get<LocalRunnerState>(`${API_PREFIX}/local-runner`);
  }
}
