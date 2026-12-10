// Run after `make docs`: exercise any.mjs, chat-bot.mjs, and syntax-check notes-app.html
// against mocked HTTP responses and SSE streams without starting an Any server.
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { readFile } from "node:fs/promises";
import test from "node:test";
import { AnyClient, AnyError } from "../../website/dist/assets/examples/any.mjs";
import { handleMessage } from "../../website/dist/assets/examples/chat-bot.mjs";

const root = new URL("../../", import.meta.url);
const jsonRes = (data, status = 200) =>
  new Response(JSON.stringify(data), { status, headers: { "content-type": "application/json" } });
const frame = (event, data) => `event: ${event}\ndata: ${JSON.stringify(data)}\n\n`;

function sseResponse(chunks, { keepOpen = true } = {}) {
  const state = { cancelled: false, aborted: false };
  const body = new ReadableStream({
    start(controller) {
      state.abort = reason => {
        state.aborted = true;
        try { controller.error(reason); } catch {}
      };
      for (const c of chunks) controller.enqueue(new TextEncoder().encode(c));
      if (!keepOpen) controller.close();
    },
    cancel() {
      state.cancelled = true;
    },
  });
  return { state, response: new Response(body, { headers: { "content-type": "text/event-stream" } }) };
}

test("notes-app.html inline module script parses cleanly", async () => {
  const html = await readFile(new URL("website/dist/assets/examples/notes-app.html", root), "utf8");
  const match = html.match(/<script type="module">\r?\n([\s\S]*?)<\/script>/);
  assert.ok(match, "notes-app.html must contain a module script");
  execFileSync(process.execPath, ["--check", "--input-type=module"], { input: match[1], encoding: "utf8" });
});

test("AnyClient REST endpoints and conflict errors", async t => {
  const prevFetch = globalThis.fetch;
  const calls = [];
  t.after(() => { globalThis.fetch = prevFetch; });

  globalThis.fetch = async (url, init = {}) => {
    const u = new URL(url);
    const parsedBody =
      typeof init.body === "string" && (init.headers?.["Content-Type"] || "").includes("json")
        ? JSON.parse(init.body)
        : init.body;
    calls.push({ method: init.method ?? "GET", path: u.pathname + u.search, headers: init.headers, body: parsedBody });

    if (u.pathname === "/v1/spaces" && (init.method ?? "GET") === "GET") {
      return jsonRes({ spaces: [{ id: "spc1", name: "Notes" }] });
    }
    if (u.pathname === "/v1/spaces" && init.method === "POST") {
      return jsonRes({ id: "spc2", name: parsedBody.name }, 201);
    }
    if (u.pathname === "/v1/spaces/spc1/objects" && init.method === "POST") {
      return jsonRes({ objectId: "obj1" }, 201);
    }
    if (u.pathname === "/v1/spaces/spc1/properties/obj1/set/any") {
      return jsonRes({ versionId: "v1", changeId: "c1", recordIds: [] });
    }
    if (u.pathname === "/v1/spaces/spc1/objects/query") {
      return jsonRes({ records: [{ id: "obj1", any: { name: "Dune" } }] });
    }
    if (u.pathname === "/v1/spaces/spc1/query") {
      return jsonRes({ records: [{ id: "r1" }] });
    }
    if (u.pathname === "/v1/spaces/spc1/modify") {
      return jsonRes({ versionId: "v2", changeId: "c2", recordIds: ["r1"] });
    }
    if (u.pathname === "/v1/spaces/spc1/delete-records") {
      return jsonRes({ versionId: "v3", changeId: "c3", recordIds: ["r1"] });
    }
    if (u.pathname.endsWith("/markdown") && init.method === "GET") {
      return jsonRes({ content: "# Hello", version: "ver-1" });
    }
    if (u.pathname.endsWith("/markdown") && init.method === "PUT") {
      if (parsedBody.ifVersion === "stale") {
        return jsonRes({
          error: { code: "markdown.conflict", message: "changed", details: { content: "# Latest", version: "ver-2" } },
        }, 409);
      }
      return jsonRes({ inserted: [], updated: ["b1"], deleted: [], unchanged: 0, version: "ver-2" });
    }
    if (u.pathname.endsWith("/markdown") && init.method === "PATCH") {
      return jsonRes({ inserted: [], updated: ["b1"], deleted: [], unchanged: 0 });
    }
    if (u.pathname.endsWith("/markdown/append")) {
      return jsonRes({ inserted: ["b2"], updated: [], deleted: [], unchanged: 0 });
    }
    if (u.pathname === "/v1/catalog/general-chat/setup") {
      return jsonRes({ bundles: [{ id: "system:general-chat/v1", installed: false, bundle: { rootId: "chat1" } }] });
    }
    if (u.pathname === "/v1/spaces/spc1/objects/chat1/chat/messages") {
      return jsonRes({ versionId: "v4", changeId: "c4", recordIds: ["msg1"] }, 201);
    }
    if (u.pathname === "/v1/spaces/spc1/search") {
      assert.equal("signal" in parsedBody, false, "search must strip AbortSignal from JSON body");
      return jsonRes({ hits: [{ objectId: "obj1", scope: "basic", data: "Hello" }], mode: "hybrid" });
    }
    if (u.pathname === "/v1/spaces/spc1/objects/obj1/files") {
      return jsonRes({ fileId: "file1", name: u.searchParams.get("name") }, 201);
    }
    if (u.pathname === "/v1/spaces/spc1/files/file1" && init.method === "DELETE") {
      return new Response(null, { status: 204 });
    }
    if (u.pathname.startsWith("/v1/processes")) {
      return jsonRes({ subscribers: 1 });
    }
    assert.fail(`unexpected call ${init.method} ${u.pathname}`);
  };

  const any = new AnyClient("http://127.0.0.1:2046/v1/");
  assert.equal((await any.listSpaces())[0].id, "spc1");
  assert.equal((await any.createSpace("Demo")).id, "spc2");
  assert.equal((await any.createObject("spc1", { type: "page" })).objectId, "obj1");
  await any.setProperties("spc1", "obj1", "any", { name: "Dune" });
  assert.equal((await any.queryObjects("spc1", { limit: 10 })).records[0].id, "obj1");
  assert.equal((await any.query("spc1", "obj1", "ds", { limit: 5 })).records[0].id, "r1");
  await any.modify("spc1", "obj1", "ds", [{ id: "", upsert: true, ops: [] }]);
  await any.deleteRecords("spc1", "obj1", "ds", ["r1"]);

  assert.equal((await any.getMarkdown("spc1", "obj1")).version, "ver-1");
  assert.equal((await any.putMarkdown("spc1", "obj1", "# New", { ifVersion: "ver-1" })).version, "ver-2");
  await assert.rejects(
    () => any.putMarkdown("spc1", "obj1", "# Clash", { ifVersion: "stale" }),
    err => err instanceof AnyError && err.status === 409 && err.code === "markdown.conflict" && err.details.version === "ver-2",
  );
  await any.patchMarkdown("spc1", "obj1", [{ oldText: "a", newText: "b" }]);
  await any.appendMarkdown("spc1", "obj1", "tail");

  const chat = await any.ensureGeneralChat("spc1");
  assert.equal(chat.rootId, "chat1");
  await any.sendChat("spc1", "chat1", { text: "hi" });
  const ac = new AbortController();
  const sr = await any.search("spc1", "hello", { limit: 5, signal: ac.signal });
  assert.equal(sr.hits.length, 1);

  const f = await any.uploadFile("spc1", "obj1", new Uint8Array([1, 2, 3]), { name: "a.bin", contentType: "application/octet-stream" });
  assert.equal(f.fileId, "file1");
  assert.equal(any.fileContentUrl("spc1", "file1", { variant: "thumb" }), "http://127.0.0.1:2046/v1/spaces/spc1/files/file1/content?variant=thumb");
  assert.equal(await any.deleteFile("spc1", "file1"), null);

  await any.startProcess({ id: "p1", kind: "agent", title: "Work", scope: "account" });
  await any.updateProcess("p1", { done: 1, total: 2 });
  await any.finishProcess("p1", { status: "done" });
  assert.ok(calls.length >= 20);
});

test("AnyClient.subscribe handles deltas, deauthorized recovery, object_deleted, and terminal faults", async t => {
  const prevFetch = globalThis.fetch;
  t.after(() => { globalThis.fetch = prevFetch; });

  // 1. Live deltas + transient 502 + deauthorized recovery + object_deleted stop
  {
    let authChecks = 0;
    let subAttempts = 0;
    const windows = [];
    const streams = [];
    globalThis.fetch = async (url, init = {}) => {
      const u = new URL(url);
      if (u.pathname === "/v1/auth") {
        authChecks++;
        if (authChecks === 2 && !u.search) return jsonRes({ authorized: false, revision: "rev-2" });
        if (u.search === "?wait=rev-2") return jsonRes({ authorized: true, accountId: "acct-1" });
        return jsonRes({ authorized: true, accountId: "acct-1" });
      }
      if (u.pathname.endsWith("/subscribe")) {
        subAttempts++;
        if (subAttempts === 1) return new Response("<html>502</html>", { status: 502 });
        if (subAttempts === 2) {
          const s = sseResponse([
            frame("ready", {}),
            frame("snapshot", { records: [{ id: "1", text: "a" }] }),
            ": keepalive\n\n",
            frame("changes", [{ versionId: "v1", added: [{ id: "2", doc: { id: "2", text: "b" } }], updated: [], removed: [{ id: "1", reason: "deleted" }] }]),
            frame("closed", { reason: "deauthorized" }),
          ]);
          streams.push(s.state);
          return s.response;
        }
        const s = sseResponse([
          frame("ready", {}),
          frame("snapshot", { records: [{ id: "3", text: "fresh" }] }),
          frame("closed", { reason: "object_deleted" }),
        ]);
        streams.push(s.state);
        return s.response;
      }
      assert.fail(`unexpected fetch ${u.pathname}`);
    };

    const any = new AnyClient();
    await any.subscribeDataset(
      "spc1",
      "chat1",
      "chat_messages",
      { sort: ["-_ver.id", "-id"], limit: 20 },
      { onWindow: rows => windows.push(rows.map(r => r.id)) },
    );

    assert.equal(subAttempts, 3);
    assert.deepEqual(windows, [["1"], ["2"], [], ["3"]]);
    assert.ok(streams.every(s => s.cancelled));
  }

  // 2. Account switch clears view and invokes onAccountChanged
  {
    let authCount = 0;
    let switchedTo = null;
    const windows = [];
    globalThis.fetch = async url => {
      const u = new URL(url);
      if (u.pathname === "/v1/auth") {
        authCount++;
        return jsonRes({ authorized: true, accountId: authCount === 1 ? "acct-1" : "acct-2" });
      }
      return sseResponse([
        frame("snapshot", { records: [{ id: "old" }] }),
        frame("closed", { reason: "server_shutdown" }),
      ]).response;
    };
    const any = new AnyClient();
    await any.subscribeObjects("spc1", { sort: ["-id"], limit: 10 }, {
      onWindow: rows => windows.push(rows.map(r => r.id)),
      onAccountChanged: next => { switchedTo = next; },
    });
    assert.equal(switchedTo, "acct-2");
    assert.deepEqual(windows, [["old"], []]);
  }

  // 3. Terminal 403 does not retry
  {
    let attempts = 0;
    globalThis.fetch = async url => {
      if (url.endsWith("/auth")) return jsonRes({ authorized: true, accountId: "acct-1" });
      attempts++;
      return jsonRes({ error: { code: "acl.forbidden", message: "denied" } }, 403);
    };
    const any = new AnyClient();
    await assert.rejects(
      () => any.subscribeObjects("spc1", { sort: ["-id"], limit: 5 }),
      err => err instanceof AnyError && err.status === 403 && err.code === "acl.forbidden",
    );
    assert.equal(attempts, 1);
  }
});

test("chat-bot handleMessage ignores agent messages and answers user + /search messages", async () => {
  const sent = [];
  const procs = [];
  const mockAny = {
    async startProcess(body) { procs.push(["start", body.id]); return { subscribers: 1 }; },
    async finishProcess(id, body) { procs.push(["finish", id, body.status]); return { subscribers: 1 }; },
    async sendChat(spaceId, chatId, body) { sent.push({ spaceId, chatId, body }); return { recordIds: ["r"] }; },
    async search(_spaceId, query) {
      return { mode: "hybrid", hits: [{ scope: "basic", data: `Hit for ${query}` }] };
    },
  };

  assert.equal(await handleMessage(mockAny, "s1", "c1", { id: "m0", text: "ignore me", agent: { name: "other", done: true } }), false);
  assert.equal(sent.length, 0);

  assert.equal(await handleMessage(mockAny, "s1", "c1", { id: "m1", text: "/search release notes" }), true);
  assert.equal(sent.length, 2);
  assert.equal(sent[0].body.agent.done, false);
  assert.equal(sent[1].body.agent.done, true);
  assert.match(sent[1].body.text, /Hit for release notes/);
  assert.deepEqual(procs.map(p => p[0]), ["start", "finish"]);
});
