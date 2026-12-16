// Smoke test against a real Marmot, skipped unless MARMOT_E2E_TARGET names the end-to-end env file (test/e2e/README.md, Targets) with MARMOT_URL and MARMOT_API_KEY. The steps run in order and share what they create; a step whose input an earlier step failed to make fails rather than skips. Calls with no hand-written wrapper (runs, pipelines, one edge, MRN resolve) go through openapi-fetch over the generated schema.
import { readFileSync } from "node:fs";
import createClient from "openapi-fetch";
import { afterAll, describe, expect, test } from "vitest";
import type { paths } from "../src/_gen/schema.js";
import { type Client, connect } from "../src/client.js";
import { NotFoundError } from "../src/errors.js";

const target = process.env.MARMOT_E2E_TARGET ?? "";

function readEnv(path: string): Record<string, string> {
  const env: Record<string, string> = {};
  for (const raw of readFileSync(path, "utf8").split("\n")) {
    const line = raw.trim();
    const i = line.indexOf("=");
    if (line && !line.startsWith("#") && i > 0) env[line.slice(0, i)] = line.slice(i + 1);
  }
  return env;
}

describe.skipIf(!target)("e2e smoke against MARMOT_E2E_TARGET", () => {
  const env = target ? readEnv(target) : {};
  const word = `sdkts${Date.now().toString(36)}${Math.floor(Math.random() * 1e6).toString(36)}`;
  const table = `${word}_orders`;
  // The second asset's name shares no word with the first, so a search for the first must leave it out.
  const dash = `sdktsrev${Date.now().toString(36)}${Math.floor(Math.random() * 1e6).toString(36)}_revenue`;
  const tableMRN = `mrn://asset/table/postgresql/${table}`;
  const dashMRN = `mrn://asset/dashboard/metabase/${dash}`;
  const pipeline = `${word}-pipeline`;
  const batchMRNs = [
    `mrn://asset/table/postgresql/${word}_b1`,
    `mrn://asset/topic/kafka/${word}_b2`,
  ];
  const s = { tableID: "", dashID: "", edgeID: "", pipelineMade: false };
  const headers: Record<string, string> = env.MARMOT_API_KEY
    ? { "X-API-Key": env.MARMOT_API_KEY }
    : { Authorization: `Bearer ${env.MARMOT_TOKEN ?? ""}` };
  const gen = createClient<paths>({ baseUrl: env.MARMOT_URL, headers });
  let client: Client;

  const need = (v: string, what: string) => {
    if (!v) throw new Error(`an earlier step did not make ${what}`);
  };
  const getClient = async () => {
    client ??= await connect({
      baseUrl: env.MARMOT_URL,
      ...(env.MARMOT_API_KEY ? { apiKey: env.MARMOT_API_KEY } : { token: env.MARMOT_TOKEN }),
    });
    return client;
  };

  afterAll(async () => {
    // Best effort, for a run that stopped half way; the delete step asserts the same calls.
    const c = await getClient();
    for (const id of [s.tableID, s.dashID]) if (id) await c.assets.delete(id).catch(() => {});
    if (s.pipelineMade)
      await gen.DELETE("/api/v1/pipelines/{pipelineName}", {
        params: { path: { pipelineName: pipeline } },
      });
  });

  test("authenticate", async () => {
    const me = (await (await getClient()).users.me()) as { id?: string; username?: string };
    expect(me.id).toBeTruthy();
    if (env.MARMOT_ADMIN_USER) expect(me.username).toBe(env.MARMOT_ADMIN_USER);
  });

  test("create", async () => {
    const a = await (await getClient()).assets.create({
      name: table,
      type: "Table",
      providers: ["PostgreSQL"],
      description: `Orders for ${word}`,
      tags: [`${word}-gold`],
    });
    s.tableID = a.id ?? "";
    expect(a.id).toBeTruthy();
    expect([a.name, a.type, a.mrn, a.providers, a.tags]).toEqual([
      table,
      "Table",
      tableMRN,
      ["PostgreSQL"],
      [`${word}-gold`],
    ]);
    // The second asset, the lineage target, exists before the search so the search has something it must leave out.
    const d = await (await getClient()).assets.create({
      name: dash,
      type: "Dashboard",
      providers: ["Metabase"],
    });
    s.dashID = d.id ?? "";
    expect(d.id).toBeTruthy();
    expect(d.mrn).toBe(dashMRN);
  });

  test("read", async () => {
    need(s.tableID, "the asset");
    const a = await (await getClient()).assets.get(s.tableID);
    expect([a.id, a.name, a.mrn, a.description, a.tags]).toEqual([
      s.tableID,
      table,
      tableMRN,
      `Orders for ${word}`,
      [`${word}-gold`],
    ]);
  });

  test("search", async () => {
    need(s.tableID, "the asset");
    const res = await (await getClient()).search(table);
    const got = (res.results ?? []).map((r) => [r.type, r.id, r.name]);
    expect(got, `search ${table}: ${JSON.stringify(got)}`).toEqual([["asset", s.tableID, table]]);
  });

  test("lineage", async () => {
    need(s.tableID, "the asset");
    need(s.dashID, "the second asset");
    const c = await getClient();
    const e = await c.lineage.write({ source: tableMRN, target: dashMRN });
    s.edgeID = e.id ?? "";
    expect(e.id).toBeTruthy();
    expect([e.source, e.target, e.type]).toEqual([tableMRN, dashMRN, "DIRECT"]);

    const g = await c.lineage.downstream(s.tableID);
    expect((g.edges ?? []).map((x) => [x.id, x.source, x.target, x.type])).toEqual([
      [s.edgeID, tableMRN, dashMRN, "DIRECT"],
    ]);
    expect((g.nodes ?? []).map((n) => [n.id, n.depth]).sort()).toEqual([
      [dashMRN, 1],
      [tableMRN, 0],
    ]);
  });

  test("batch", async () => {
    const start = await gen.POST("/api/v1/runs/start", {
      body: { pipeline_name: pipeline, source_name: "sdk-ts", config: {} },
    });
    expect(start.response.status, JSON.stringify(start.error)).toBe(200);
    s.pipelineMade = true;
    const runID = start.data?.run_id ?? "";
    expect(runID).toBeTruthy();
    expect([start.data?.status, start.data?.pipeline_name]).toEqual(["running", pipeline]);

    const batch = await gen.POST("/api/v1/runs/assets/batch", {
      body: {
        pipeline_name: pipeline,
        source_name: "sdk-ts",
        run_id: runID,
        assets: [
          { name: `${word}_b1`, mrn: batchMRNs[0], type: "Table", providers: ["PostgreSQL"] },
          { name: `${word}_b2`, type: "Topic", providers: ["Kafka"] },
        ],
      },
    });
    expect(batch.response.status, JSON.stringify(batch.error)).toBe(200);
    expect((batch.data?.assets ?? []).map((r) => [r.mrn, r.status, r.error])).toEqual([
      [batchMRNs[0], "created", undefined],
      [batchMRNs[1], "created", undefined],
    ]);
    const done = await gen.POST("/api/v1/runs/complete", {
      body: { run_id: runID, status: "completed" },
    });
    expect(done.response.status, JSON.stringify(done.error)).toBe(200);

    const c = await getClient();
    for (const [i, mrn] of batchMRNs.entries()) {
      const ref = await gen.GET("/api/v1/mrn/resolve", { params: { query: { mrn } } });
      expect(ref.response.status, JSON.stringify(ref.error)).toBe(200);
      const a = await c.assets.get(ref.data?.id ?? "");
      expect([a.name, a.mrn]).toEqual([`${word}_b${i + 1}`, mrn]);
    }
  });

  test("delete", async () => {
    need(s.tableID, "the asset");
    need(s.dashID, "the second asset");
    need(s.edgeID, "the edge");
    const c = await getClient();
    for (const id of [s.tableID, s.dashID]) {
      await c.assets.delete(id);
      await expect(c.assets.get(id)).rejects.toBeInstanceOf(NotFoundError);
    }
    s.tableID = "";
    s.dashID = "";
    const edge = await gen.GET("/api/v1/lineage/direct/{id}", {
      params: { path: { id: s.edgeID } },
    });
    expect(edge.response.status).toBe(404);

    if (!s.pipelineMade) throw new Error("the batch step made no pipeline to delete");
    const res = await gen.DELETE("/api/v1/pipelines/{pipelineName}", {
      params: { path: { pipelineName: pipeline } },
    });
    expect(res.response.status, JSON.stringify(res.error)).toBe(200);
    s.pipelineMade = false;
    expect([res.data?.assets_deleted, [...(res.data?.deleted_entity_mrns ?? [])].sort()]).toEqual([
      2,
      batchMRNs,
    ]);
    for (const mrn of batchMRNs) {
      const ref = await gen.GET("/api/v1/mrn/resolve", { params: { query: { mrn } } });
      expect(ref.response.status).toBe(404);
    }
  });
});
