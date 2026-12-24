import { describe, expect, test, vi } from "vitest";
import type { Credential } from "../src/auth/index.js";
import { Client } from "../src/client.js";
import {
  AuthError,
  isNotFound,
  isRateLimit,
  NotFoundError,
  RateLimitError,
  ServerError,
  ValidationError,
} from "../src/errors.js";
import type { Asset, GlossaryTerm, User } from "../src/index.js";

function makeClient(fetchImpl: typeof fetch, credential?: Credential): Client {
  return new Client({
    baseUrl: "http://m",
    credential: credential ?? { token: "test-key", scheme: "X-API-Key", source: "test" },
    fetchImpl,
  });
}

describe("resource modules", () => {
  test("actions list joins statuses and leaves out what was not asked for", async () => {
    const fetchImpl = vi.fn(async (url: URL | string) => {
      const u = new URL(url.toString());
      expect(u.pathname).toBe("/api/v1/actions");
      expect(u.searchParams.get("status")).toBe("pending,approving");
      expect(u.searchParams.get("waiting")).toBe("true");
      expect(u.searchParams.has("statuses")).toBe(false);
      expect(u.searchParams.has("pipeline")).toBe(false);
      return new Response(JSON.stringify({ actions: [], total: 0 }), { status: 200 });
    });
    const client = makeClient(fetchImpl as unknown as typeof fetch);
    await client.actions.list({ statuses: ["pending", "approving"], waiting: true });
    expect(fetchImpl).toHaveBeenCalledOnce();
  });

  test("pipelineTools set always sends both tools and triggers", async () => {
    const fetchImpl = vi.fn(async (url: URL | string, init?: RequestInit) => {
      expect(new URL(url.toString()).pathname).toBe("/api/v1/pipeline-tools/p1");
      expect(init?.method).toBe("PUT");
      expect(JSON.parse(init?.body as string)).toEqual({ tools: ["restart"], triggers: {} });
      return new Response(JSON.stringify({ pipeline_id: "p1" }), { status: 200 });
    });
    const client = makeClient(fetchImpl as unknown as typeof fetch);
    await client.pipelineTools.set("p1", { tools: ["restart"] });
    expect(fetchImpl).toHaveBeenCalledOnce();
  });

  test("an error carries the server's code, and none when the server gave none", async () => {
    const answers = [
      new Response(JSON.stringify({ error: "Plugins are still loading", code: "starting" }), {
        status: 503,
      }),
      new Response(JSON.stringify({ error: "It runs elsewhere", code: "not_eligible" }), {
        status: 409,
      }),
      new Response(JSON.stringify({ error: "Unauthorized" }), { status: 401 }),
      new Response("<html>", { status: 502 }),
    ];
    const client = makeClient(vi.fn(async () => answers.shift()) as unknown as typeof fetch);
    const failure = () => client.pipelineTools.get("p1").catch((err: unknown) => err);
    const starting = await failure();
    expect(starting).toBeInstanceOf(ServerError);
    expect(starting).toMatchObject({ code: "starting", message: "Plugins are still loading" });
    expect(await failure()).toMatchObject({ code: "not_eligible", statusCode: 409 });
    expect(await failure()).toMatchObject({ code: undefined, message: "Unauthorized" });
    expect(await failure()).toMatchObject({ code: undefined, message: "HTTP 502" });
  });

  test("search sends query and filters", async () => {
    const fetchImpl = vi.fn(async (url: URL | string, init?: RequestInit) => {
      expect(url.toString()).toContain("/api/v1/search");
      // The server reads the text from q (docs/swagger.yaml getSearch), so this once asserted query=orders, which the server ignores
      expect(url.toString()).toContain("q=orders");
      expect(url.toString()).toContain("asset_types=table");
      expect(url.toString()).toContain("limit=10");
      const headers = init?.headers as Record<string, string>;
      expect(headers["X-API-Key"]).toBe("test-key");
      return new Response(JSON.stringify({ results: [{ id: "a1" }] }), { status: 200 });
    });
    const client = makeClient(fetchImpl as unknown as typeof fetch);
    const out = (await client.search("orders", { types: ["table"], limit: 10 })) as {
      results: Array<{ id: string }>;
    };
    expect(out.results[0]?.id).toBe("a1");
  });

  test("search sends multiple asset types and providers as one comma-separated value each", async () => {
    const fetchImpl = vi.fn(async (url: URL | string) => {
      const u = new URL(url.toString());
      expect(u.searchParams.getAll("q")).toEqual(["orders"]);
      expect(u.searchParams.has("query")).toBe(false);
      expect(u.searchParams.getAll("asset_types")).toEqual(["table,view"]);
      expect(u.searchParams.getAll("providers")).toEqual(["postgresql,snowflake"]);
      expect(u.searchParams.get("offset")).toBe("5");
      return new Response(JSON.stringify({ results: [] }), { status: 200 });
    });
    const client = makeClient(fetchImpl as unknown as typeof fetch);
    await client.search("orders", {
      types: ["table", "view"],
      providers: ["postgresql", "snowflake"],
      offset: 5,
    });
    expect(fetchImpl).toHaveBeenCalledOnce();
  });

  test("assets.get", async () => {
    const fetchImpl = vi.fn(async (url: URL | string) => {
      expect(url.toString()).toBe("http://m/api/v1/assets/abc");
      return new Response(JSON.stringify({ id: "abc", name: "orders" }), { status: 200 });
    });
    const client = makeClient(fetchImpl as unknown as typeof fetch);
    const a = (await client.assets.get("abc")) as { name: string };
    expect(a.name).toBe("orders");
  });

  test("assets.find returns null on 404", async () => {
    const fetchImpl = vi.fn(
      async () => new Response(JSON.stringify({ error: "nf" }), { status: 404 }),
    );
    const client = makeClient(fetchImpl as unknown as typeof fetch);
    const out = await client.assets.find({ type: "T", service: "s", name: "n" });
    expect(out).toBeNull();
  });

  test("assets.lookup raises on 404", async () => {
    const fetchImpl = vi.fn(
      async () => new Response(JSON.stringify({ error: "nf" }), { status: 404 }),
    );
    const client = makeClient(fetchImpl as unknown as typeof fetch);
    await expect(client.assets.lookup({ type: "T", service: "s", name: "n" })).rejects.toThrow(
      NotFoundError,
    );
  });

  test("lineage.write defaults type", async () => {
    const fetchImpl = vi.fn(async (_url: URL | string, init?: RequestInit) => {
      const body = JSON.parse(init?.body as string);
      expect(body).toEqual({ source: "a", target: "b", type: "DIRECT" });
      return new Response(JSON.stringify({ id: "edge-1" }), { status: 200 });
    });
    const client = makeClient(fetchImpl as unknown as typeof fetch);
    await client.lineage.write({ source: "a", target: "b" });
  });

  test("lineage.batch normalizes tuples", async () => {
    const fetchImpl = vi.fn(async (_url: URL | string, init?: RequestInit) => {
      const body = JSON.parse(init?.body as string);
      expect(body).toEqual([
        { source: "a", target: "b", type: "DIRECT" },
        { source: "c", target: "d", type: "writes" },
      ]);
      return new Response(JSON.stringify([]), { status: 200 });
    });
    const client = makeClient(fetchImpl as unknown as typeof fetch);
    await client.lineage.batch([
      ["a", "b"],
      ["c", "d", "writes"],
    ]);
  });

  test("401 throws AuthError when no refresh", async () => {
    const fetchImpl = vi.fn(
      async () => new Response(JSON.stringify({ error_description: "expired" }), { status: 401 }),
    );
    const client = makeClient(fetchImpl as unknown as typeof fetch);
    await expect(client.assets.get("x")).rejects.toThrow(/expired/);
  });

  test("5xx throws ServerError with status", async () => {
    const fetchImpl = vi.fn(async () => new Response("oops", { status: 503 }));
    const client = makeClient(fetchImpl as unknown as typeof fetch);
    try {
      await client.assets.get("x");
      throw new Error("expected throw");
    } catch (e) {
      expect(e).toBeInstanceOf(ServerError);
      expect((e as ServerError).statusCode).toBe(503);
    }
  });

  test("Bearer credential uses Authorization header", async () => {
    const fetchImpl = vi.fn(async (_url: URL | string, init?: RequestInit) => {
      const headers = init?.headers as Record<string, string>;
      expect(headers.Authorization).toBe("Bearer jwt");
      return new Response(JSON.stringify({ results: [] }), { status: 200 });
    });
    const client = makeClient(fetchImpl as unknown as typeof fetch, {
      token: "jwt",
      scheme: "Bearer",
      source: "test",
    });
    await client.search("x");
  });

  test("refresh on 401 retries with new token", async () => {
    let calls = 0;
    const fetchImpl = vi.fn(async (_url: URL | string, init?: RequestInit) => {
      calls++;
      const auth = (init?.headers as Record<string, string> | undefined)?.Authorization;
      if (calls === 1) {
        expect(auth).toBe("Bearer old-jwt");
        return new Response("", { status: 401 });
      }
      expect(auth).toBe("Bearer new-jwt");
      return new Response(JSON.stringify({ results: [] }), { status: 200 });
    });
    const refresh = vi.fn(
      async (): Promise<Credential> => ({
        token: "new-jwt",
        scheme: "Bearer",
        refresh,
        source: "r",
      }),
    );
    const client = makeClient(fetchImpl as unknown as typeof fetch, {
      token: "old-jwt",
      scheme: "Bearer",
      refresh,
      source: "r",
    });
    await client.search("x");
    expect(refresh).toHaveBeenCalledOnce();
  });

  test("AuthError vs ServerError type guards", () => {
    expect(new AuthError("x")).toBeInstanceOf(AuthError);
    expect(new ServerError("x", 500).statusCode).toBe(500);
  });

  test("assets.get returns a typed Asset", async () => {
    const fetchImpl = vi.fn(
      async () =>
        new Response(JSON.stringify({ id: "abc", name: "orders", type: "Table" }), {
          status: 200,
        }),
    );
    const client = makeClient(fetchImpl as unknown as typeof fetch);
    const asset: Asset = await client.assets.get("abc");
    expect(asset.name).toBe("orders");
    expect(asset.type).toBe("Table");
  });

  test("assets.search forwards filters as query params", async () => {
    const fetchImpl = vi.fn(async (url: URL | string) => {
      const u = url.toString();
      expect(u).toContain("/api/v1/assets/search");
      expect(u).toContain("q=orders");
      expect(u).toContain("types=table");
      expect(u).toContain("services=postgres");
      expect(u).toContain("tags=pii");
      return new Response(JSON.stringify({ assets: [], total: 0 }), { status: 200 });
    });
    const client = makeClient(fetchImpl as unknown as typeof fetch);
    await client.assets.search({
      query: "orders",
      types: ["table"],
      providers: ["postgres"],
      tags: ["pii"],
    });
  });

  test("assets.summary returns AssetSummaryResponse", async () => {
    const fetchImpl = vi.fn(async (url: URL | string) => {
      expect(url.toString()).toContain("/api/v1/assets/summary");
      return new Response(JSON.stringify({ providers: { postgres: 5 } }), { status: 200 });
    });
    const client = makeClient(fetchImpl as unknown as typeof fetch);
    const out = await client.assets.summary();
    expect(out.providers?.postgres).toBe(5);
  });

  test("assets.addTag POSTs to /assets/tags/{id}", async () => {
    const fetchImpl = vi.fn(async (url: URL | string, init?: RequestInit) => {
      expect(url.toString()).toBe("http://m/api/v1/assets/tags/abc");
      expect(init?.method).toBe("POST");
      expect(JSON.parse(init?.body as string)).toEqual({ tag: "pii" });
      return new Response(JSON.stringify({ id: "abc", tags: ["pii"] }), { status: 200 });
    });
    const client = makeClient(fetchImpl as unknown as typeof fetch);
    const out = await client.assets.addTag("abc", "pii");
    expect(out.tags).toEqual(["pii"]);
  });

  test("assets.removeTag DELETEs with a body", async () => {
    const fetchImpl = vi.fn(async (url: URL | string, init?: RequestInit) => {
      expect(url.toString()).toBe("http://m/api/v1/assets/tags/abc");
      expect(init?.method).toBe("DELETE");
      expect(JSON.parse(init?.body as string)).toEqual({ tag: "pii" });
      return new Response(JSON.stringify({ id: "abc", tags: [] }), { status: 200 });
    });
    const client = makeClient(fetchImpl as unknown as typeof fetch);
    await client.assets.removeTag("abc", "pii");
  });

  test("lineage.get attaches direction and depth", async () => {
    const fetchImpl = vi.fn(async (url: URL | string) => {
      const u = url.toString();
      expect(u).toContain("/api/v1/lineage/assets/abc");
      expect(u).toContain("direction=upstream");
      expect(u).toContain("depth=3");
      return new Response(JSON.stringify({ edges: [], nodes: [] }), { status: 200 });
    });
    const client = makeClient(fetchImpl as unknown as typeof fetch);
    await client.lineage.upstream("abc", { depth: 3 });
  });

  test("lineage.write attaches jobMrn when provided", async () => {
    const fetchImpl = vi.fn(async (_url: URL | string, init?: RequestInit) => {
      expect(JSON.parse(init?.body as string)).toEqual({
        source: "a",
        target: "b",
        type: "DIRECT",
        job_mrn: "job/123",
      });
      return new Response(JSON.stringify({ id: "e1" }), { status: 200 });
    });
    const client = makeClient(fetchImpl as unknown as typeof fetch);
    await client.lineage.write({ source: "a", target: "b", jobMrn: "job/123" });
  });

  test("glossary.create posts typed body", async () => {
    const fetchImpl = vi.fn(async (url: URL | string, init?: RequestInit) => {
      expect(url.toString()).toBe("http://m/api/v1/glossary/");
      expect(JSON.parse(init?.body as string)).toEqual({
        name: "PII",
        definition: "Personally Identifiable Information",
        description: "Sensitive data",
      });
      return new Response(JSON.stringify({ id: "term-1", name: "PII" }), { status: 200 });
    });
    const client = makeClient(fetchImpl as unknown as typeof fetch);
    const term: GlossaryTerm = await client.glossary.create({
      name: "PII",
      definition: "Personally Identifiable Information",
      description: "Sensitive data",
    });
    expect(term.id).toBe("term-1");
  });

  test("glossary.update sends empty text and leaves out what was not given", async () => {
    const sent: unknown[] = [];
    const fetchImpl = vi.fn(async (_url: URL | string, init?: RequestInit) => {
      sent.push(JSON.parse(init?.body as string));
      return new Response(JSON.stringify({ id: "t1" }), { status: 200 });
    });
    const client = makeClient(fetchImpl as unknown as typeof fetch);
    await client.glossary.update("t1", { description: "", parentTermId: "" });
    await client.glossary.update("t1", { name: "Refund", description: undefined });
    expect(sent).toEqual([{ description: "", parent_term_id: "" }, { name: "Refund" }]);
  });

  test("glossary.list passes pagination", async () => {
    const fetchImpl = vi.fn(async (url: URL | string) => {
      const u = url.toString();
      expect(u).toContain("/api/v1/glossary/list");
      expect(u).toContain("limit=50");
      expect(u).toContain("offset=10");
      return new Response(JSON.stringify({ terms: [], total: 0 }), { status: 200 });
    });
    const client = makeClient(fetchImpl as unknown as typeof fetch);
    await client.glossary.list({ limit: 50, offset: 10 });
  });

  test("users.me hits /users/me", async () => {
    const fetchImpl = vi.fn(async (url: URL | string) => {
      expect(url.toString()).toBe("http://m/api/v1/users/me");
      return new Response(JSON.stringify({ id: "u1", username: "alice" }), { status: 200 });
    });
    const client = makeClient(fetchImpl as unknown as typeof fetch);
    const me: User = await client.users.me();
    expect(me.username).toBe("alice");
  });

  test("teams.members hits /teams/{id}/members", async () => {
    const fetchImpl = vi.fn(async (url: URL | string) => {
      expect(url.toString()).toBe("http://m/api/v1/teams/team-1/members");
      return new Response(JSON.stringify({ members: [{ id: "m1" }] }), { status: 200 });
    });
    const client = makeClient(fetchImpl as unknown as typeof fetch);
    const out = await client.teams.members("team-1");
    expect(out.members?.[0]?.id).toBe("m1");
  });

  test("plugins.updateCommunity posts the reviewed digest to /plugins/community/{namespace}/{name}/update", async () => {
    const fetchImpl = vi.fn(async (url: URL | string, init?: RequestInit) => {
      expect(url.toString()).toBe("http://m/api/v1/plugins/community/kelp-data/warehouse/update");
      expect(init?.method).toBe("POST");
      expect(JSON.parse(init?.body as string)).toEqual({ ref: "", digest: "sha256:abc" });
      return new Response(JSON.stringify({ id: "kelp-data/warehouse", version: "0.2.0" }), {
        status: 200,
      });
    });
    const client = makeClient(fetchImpl as unknown as typeof fetch);
    const out = await client.plugins.updateCommunity("kelp-data/warehouse", {
      ref: "",
      digest: "sha256:abc",
    });
    expect(out.version).toBe("0.2.0");
  });

  test("plugins.removeCommunity refuses an ID that is not namespace/name", async () => {
    const fetchImpl = vi.fn();
    const client = makeClient(fetchImpl as unknown as typeof fetch);
    await expect(client.plugins.removeCommunity("warehouse")).rejects.toThrow("namespace/name");
    await expect(client.plugins.removeCommunity("a/b/c")).rejects.toThrow("namespace/name");
    expect(fetchImpl).not.toHaveBeenCalled();
  });

  test("apiKeys.create posts CreateAPIKeyRequest", async () => {
    const fetchImpl = vi.fn(async (url: URL | string, init?: RequestInit) => {
      expect(url.toString()).toBe("http://m/api/v1/users/apikeys");
      expect(JSON.parse(init?.body as string)).toEqual({ name: "ci", expires_in_days: 30 });
      return new Response(JSON.stringify({ id: "k1", key: "raw-secret" }), { status: 200 });
    });
    const client = makeClient(fetchImpl as unknown as typeof fetch);
    const out = await client.apiKeys.create({ name: "ci", expiresInDays: 30 });
    expect(out.key).toBe("raw-secret");
  });

  test("metrics.topAssets passes start/end", async () => {
    const fetchImpl = vi.fn(async (url: URL | string) => {
      const u = url.toString();
      expect(u).toContain("/api/v1/metrics/top-assets");
      expect(u).toContain("start=2025-01-01");
      expect(u).toContain("end=2025-02-01");
      expect(u).toContain("limit=5");
      return new Response(JSON.stringify([{ asset_id: "a1", count: 10 }]), { status: 200 });
    });
    const client = makeClient(fetchImpl as unknown as typeof fetch);
    const out = await client.metrics.topAssets({
      start: "2025-01-01T00:00:00Z",
      end: "2025-02-01T00:00:00Z",
      limit: 5,
    });
    expect(out[0]?.count).toBe(10);
  });

  test("owners.search hits /owners/search", async () => {
    const fetchImpl = vi.fn(async (url: URL | string) => {
      const u = url.toString();
      expect(u).toContain("/api/v1/owners/search");
      expect(u).toContain("q=alice");
      return new Response(JSON.stringify({ owners: [] }), { status: 200 });
    });
    const client = makeClient(fetchImpl as unknown as typeof fetch);
    await client.owners.search("alice");
  });

  test("runs.entities passes filters", async () => {
    const fetchImpl = vi.fn(async (url: URL | string) => {
      const u = url.toString();
      expect(u).toContain("/api/v1/runs/run-1/entities");
      expect(u).toContain("entity_type=asset");
      expect(u).toContain("status=failed");
      return new Response(JSON.stringify({ entities: [], total: 0 }), { status: 200 });
    });
    const client = makeClient(fetchImpl as unknown as typeof fetch);
    await client.runs.entities("run-1", { entityType: "asset", status: "failed" });
  });

  test("admin.reindex POSTs to /admin/search/reindex", async () => {
    const fetchImpl = vi.fn(async (url: URL | string, init?: RequestInit) => {
      expect(url.toString()).toBe("http://m/api/v1/admin/search/reindex");
      expect(init?.method).toBe("POST");
      return new Response(JSON.stringify({ status: "accepted" }), { status: 202 });
    });
    const client = makeClient(fetchImpl as unknown as typeof fetch);
    const out = await client.admin.reindex();
    expect(out.status).toBe("accepted");
  });

  test("agentRuns.create normalizes tool calls and timestamps", async () => {
    const fetchImpl = vi.fn(async (url: URL | string, init?: RequestInit) => {
      expect(url.toString()).toBe("http://m/api/v1/agents/runs");
      const body = JSON.parse(init?.body as string);
      expect(body).toMatchObject({
        agent_mrn: "marmot://lc/agent/explorer",
        run_id: "r-1",
        status: "completed",
        started_at: "2025-01-02T03:04:05.000Z",
        tokens_in: 100,
        tokens_out: 200,
      });
      expect(body.tool_calls).toEqual([
        {
          tool_name: "search",
          started_at: "2025-01-02T03:04:05.000Z",
          status: "success",
          target_mrn: "postgres://orders",
          duration_ms: 12,
        },
      ]);
      return new Response(JSON.stringify({ id: "agent-run-1" }), { status: 200 });
    });
    const client = makeClient(fetchImpl as unknown as typeof fetch);
    const t = new Date("2025-01-02T03:04:05Z");
    await client.agentRuns.create({
      agentMrn: "marmot://lc/agent/explorer",
      runId: "r-1",
      startedAt: t,
      status: "completed",
      tokensIn: 100,
      tokensOut: 200,
      toolCalls: [
        { toolName: "search", startedAt: t, targetMrn: "postgres://orders", durationMs: 12 },
      ],
    });
  });

  test("400 throws ValidationError", async () => {
    const fetchImpl = vi.fn(
      async () => new Response(JSON.stringify({ error: "bad" }), { status: 400 }),
    );
    const client = makeClient(fetchImpl as unknown as typeof fetch);
    await expect(client.assets.get("x")).rejects.toBeInstanceOf(ValidationError);
  });

  test("429 throws RateLimitError and isRateLimit returns true", async () => {
    const fetchImpl = vi.fn(
      async () => new Response(JSON.stringify({ error: "slow down" }), { status: 429 }),
    );
    const client = makeClient(fetchImpl as unknown as typeof fetch);
    try {
      await client.assets.get("x");
      throw new Error("expected throw");
    } catch (e) {
      expect(isRateLimit(e)).toBe(true);
      expect(e).toBeInstanceOf(RateLimitError);
    }
  });

  test("isNotFound type guard", async () => {
    const fetchImpl = vi.fn(
      async () => new Response(JSON.stringify({ error: "nope" }), { status: 404 }),
    );
    const client = makeClient(fetchImpl as unknown as typeof fetch);
    try {
      await client.assets.get("x");
      throw new Error("expected throw");
    } catch (e) {
      expect(isNotFound(e)).toBe(true);
    }
  });
});
