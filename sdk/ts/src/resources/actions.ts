import type { components } from "../_gen/schema.js";
import type { Transport } from "../_http.js";
import type { AssetToolList, ToolAction, ToolActionEventList, ToolActionList } from "../_models.js";
import { API_PREFIX } from "./index.js";

type ActionSettings = components["schemas"]["actions.Settings"];
type LogVerification = components["schemas"]["actions.LogVerification"];

export interface ListActionsOptions {
  /** Only these statuses, such as `pending`. */
  statuses?: string[];
  /** Only changes to the pipeline with this ID. */
  pipeline?: string;
  /** Only changes that wait for the caller's approval. */
  waiting?: boolean;
  search?: string;
  limit?: number;
  offset?: number;
}

/**
 * The changes asked for through plugin tools. People decide them in Marmot, signed in as themselves, so nothing here
 * approves one.
 */
export class ActionsResource {
  constructor(private readonly transport: Transport) {}

  async list(opts: ListActionsOptions = {}): Promise<ToolActionList> {
    const { statuses, ...query } = opts;
    return this.transport.get<ToolActionList>(`${API_PREFIX}/actions`, {
      ...query,
      ...(statuses?.length ? { status: statuses.join(",") } : {}),
    });
  }

  async get(id: string): Promise<ToolAction> {
    return this.transport.get<ToolAction>(`${API_PREFIX}/actions/${encodeURIComponent(id)}`);
  }

  /** What happened to a change, oldest first. */
  async events(id: string): Promise<ToolActionEventList> {
    return this.transport.get<ToolActionEventList>(
      `${API_PREFIX}/actions/${encodeURIComponent(id)}/events`,
    );
  }

  /** The tools that can act on an asset. */
  async forAsset(assetId: string): Promise<AssetToolList> {
    return this.transport.get<AssetToolList>(
      `${API_PREFIX}/assets/tools/${encodeURIComponent(assetId)}`,
    );
  }

  async settings(): Promise<ActionSettings> {
    return this.transport.get<ActionSettings>(`${API_PREFIX}/actions/settings`);
  }

  /** Stops every change until a person resumes them in Marmot. */
  async pause(reason?: string): Promise<ActionSettings> {
    return this.transport.put<ActionSettings>(`${API_PREFIX}/actions/settings`, {
      paused: true,
      ...(reason ? { reason } : {}),
    });
  }

  /** Checks the action log, also against what an earlier check returned when that is given. */
  async verifyLog(earlier?: { entries: number; head: string }): Promise<LogVerification> {
    return this.transport.get<LogVerification>(
      `${API_PREFIX}/actions/log/verify`,
      earlier ? { entries: earlier.entries, head: earlier.head } : {},
    );
  }
}
