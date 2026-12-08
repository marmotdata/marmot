import type { Transport } from "../_http.js";
import type { SearchResponse } from "../_models.js";
import { API_PREFIX } from "./index.js";

export interface SearchOptions {
  /** Asset types to filter assets by, sent as the server's comma-separated `asset_types`. */
  types?: string[];
  /** Providers to filter assets by, sent as the server's comma-separated `providers`. */
  providers?: string[];
  limit?: number;
  offset?: number;
}

export class SearchResource {
  constructor(private readonly transport: Transport) {}

  async query(query: string, opts: SearchOptions = {}): Promise<SearchResponse> {
    // GET /api/v1/search reads the text from `q` and each asset filter as one comma-separated value
    const params: Record<string, unknown> = { q: query };
    if (opts.types?.length) params.asset_types = opts.types.join(",");
    if (opts.providers?.length) params.providers = opts.providers.join(",");
    if (opts.limit !== undefined) params.limit = opts.limit;
    if (opts.offset !== undefined) params.offset = opts.offset;
    return this.transport.get<SearchResponse>(`${API_PREFIX}/search`, params);
  }
}
