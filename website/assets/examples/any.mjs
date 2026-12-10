// Minimal zero-dependency JS client for Any's local HTTP + SSE API.
// Works in Node.js 18+ and browsers on allowlisted origins (localhost:5173).

const enc = encodeURIComponent;

export class AnyError extends Error {
  constructor(message, { status = 0, code = "request.failed", details = null } = {}) {
    super(message);
    this.name = "AnyError";
    this.status = status;
    this.code = code;
    this.details = details;
  }
}

function sleep(ms, signal) {
  if (signal?.aborted) return Promise.resolve();
  return new Promise(resolve => {
    const timer = setTimeout(() => {
      signal?.removeEventListener("abort", onAbort);
      resolve();
    }, ms);
    const onAbort = () => {
      clearTimeout(timer);
      resolve();
    };
    signal?.addEventListener("abort", onAbort, { once: true });
  });
}

async function* parseSSE(stream) {
  const reader = stream.pipeThrough(new TextDecoderStream()).getReader();
  let buf = "";
  try {
    while (true) {
      const { value, done } = await reader.read();
      if (done) break;
      buf = (buf + value).replaceAll("\r\n", "\n");
      let cut;
      while ((cut = buf.indexOf("\n\n")) !== -1) {
        const block = buf.slice(0, cut);
        buf = buf.slice(cut + 2);
        let event = "message";
        const dataLines = [];
        for (const line of block.split("\n")) {
          if (!line || line.startsWith(":")) continue;
          if (line.startsWith("event:")) event = line.slice(6).trim();
          else if (line.startsWith("data:")) dataLines.push(line.slice(5).trimStart());
        }
        if (dataLines.length > 0) {
          yield { event, data: JSON.parse(dataLines.join("\n")) };
        }
      }
    }
  } finally {
    await reader.cancel().catch(() => {});
  }
}

async function readError(res) {
  const text = await res.text().catch(() => "");
  if (text) {
    try {
      const parsed = JSON.parse(text);
      if (parsed?.error) {
        return new AnyError(parsed.error.message || `HTTP ${res.status}`, {
          status: res.status,
          code: parsed.error.code || `http.${res.status}`,
          details: parsed.error.details ?? null,
        });
      }
    } catch {
      // Non-JSON error body (e.g., proxy 502 HTML).
    }
  }
  return new AnyError(text.trim() || `HTTP ${res.status}`, {
    status: res.status,
    code: `http.${res.status}`,
  });
}

export class AnyClient {
  constructor(base = "http://127.0.0.1:2046/v1") {
    this.base = base.replace(/\/+$/, "");
  }

  async request(path, { method = "GET", body, headers = {}, signal } = {}) {
    const reqHeaders = { Accept: "application/json", ...headers };
    let payload = body;
    if (body !== undefined && typeof body === "object" && !(body instanceof Uint8Array) && !(body instanceof ArrayBuffer) && typeof Blob !== "undefined" && !(body instanceof Blob)) {
      if (!reqHeaders["Content-Type"] && !reqHeaders["content-type"]) {
        reqHeaders["Content-Type"] = "application/json";
      }
      payload = JSON.stringify(body);
    }
    const res = await fetch(`${this.base}${path}`, {
      method,
      headers: reqHeaders,
      body: payload,
      signal,
    });
    if (!res.ok) throw await readError(res);
    if (res.status === 204) return null;
    const ct = res.headers.get("content-type") || "";
    return ct.includes("application/json") ? res.json() : res.text();
  }

  auth({ wait, signal } = {}) {
    const q = wait ? `?wait=${enc(wait)}` : "";
    return this.request(`/auth${q}`, { signal });
  }

  health({ signal } = {}) {
    return this.request("/health", { signal });
  }

  async listSpaces({ status, signal } = {}) {
    const q = status ? `?status=${enc(status)}` : "";
    const res = await this.request(`/spaces${q}`, { signal });
    return res.spaces ?? [];
  }

  createSpace(name, extra = {}, { signal } = {}) {
    const body = name === undefined ? extra : { name, ...extra };
    return this.request("/spaces", { method: "POST", body, signal });
  }

  createObject(spaceId, body, { signal } = {}) {
    return this.request(`/spaces/${enc(spaceId)}/objects`, { method: "POST", body, signal });
  }

  setProperties(spaceId, objectId, ownerId, patch, { signal } = {}) {
    return this.request(
      `/spaces/${enc(spaceId)}/properties/${enc(objectId)}/set/${enc(ownerId)}`,
      { method: "POST", body: { patch }, signal },
    );
  }

  queryObjects(spaceId, body = {}, { signal } = {}) {
    return this.request(`/spaces/${enc(spaceId)}/objects/query`, { method: "POST", body, signal });
  }

  query(spaceId, objectId, dataset, body = {}, { signal } = {}) {
    return this.request(`/spaces/${enc(spaceId)}/query`, {
      method: "POST",
      body: { objectId, dataset, ...body },
      signal,
    });
  }

  modify(spaceId, objectId, dataset, records, { scope, traceIds, signal } = {}) {
    const body = { objectId, dataset, records };
    if (scope !== undefined) body.scope = scope;
    if (traceIds !== undefined) body.traceIds = traceIds;
    return this.request(`/spaces/${enc(spaceId)}/modify`, { method: "POST", body, signal });
  }

  deleteRecords(spaceId, objectId, dataset, recordIds, { signal } = {}) {
    return this.request(`/spaces/${enc(spaceId)}/delete-records`, {
      method: "POST",
      body: { objectId, dataset, recordIds },
      signal,
    });
  }

  getMarkdown(spaceId, objectId, collection = "editor_blocks", { signal } = {}) {
    return this.request(
      `/spaces/${enc(spaceId)}/objects/${enc(objectId)}/editor/${enc(collection)}/markdown`,
      { signal },
    );
  }

  putMarkdown(spaceId, objectId, content, { ifVersion, collection = "editor_blocks", signal } = {}) {
    const body = ifVersion !== undefined ? { content, ifVersion } : { content };
    return this.request(
      `/spaces/${enc(spaceId)}/objects/${enc(objectId)}/editor/${enc(collection)}/markdown`,
      { method: "PUT", body, signal },
    );
  }

  patchMarkdown(spaceId, objectId, edits, collection = "editor_blocks", { signal } = {}) {
    return this.request(
      `/spaces/${enc(spaceId)}/objects/${enc(objectId)}/editor/${enc(collection)}/markdown`,
      { method: "PATCH", body: { edits }, signal },
    );
  }

  appendMarkdown(spaceId, objectId, content, collection = "editor_blocks", { signal } = {}) {
    return this.request(
      `/spaces/${enc(spaceId)}/objects/${enc(objectId)}/editor/${enc(collection)}/markdown/append`,
      { method: "POST", body: { content }, signal },
    );
  }

  async ensureGeneralChat(spaceId, { signal } = {}) {
    const res = await this.request("/catalog/general-chat/setup", {
      method: "POST",
      body: { spaceId },
      signal,
    });
    const entry = res.bundles?.[0];
    return {
      rootId: entry?.bundle?.rootId ?? null,
      bundle: entry?.bundle ?? null,
      installed: Boolean(entry?.installed),
      raw: res,
    };
  }

  sendChat(spaceId, chatId, body, { signal } = {}) {
    return this.request(`/spaces/${enc(spaceId)}/objects/${enc(chatId)}/chat/messages`, {
      method: "POST",
      body,
      signal,
    });
  }

  search(spaceId, query, { signal, ...opts } = {}) {
    return this.request(`/spaces/${enc(spaceId)}/search`, {
      method: "POST",
      body: { query, ...opts },
      signal,
    });
  }

  uploadFile(spaceId, objectId, bytes, { name, contentType = "application/octet-stream", variant, variantOf, signal } = {}) {
    const params = new URLSearchParams();
    if (name) params.set("name", name);
    if (variant) params.set("variant", variant);
    if (variantOf) params.set("variantOf", variantOf);
    const qs = params.toString() ? `?${params}` : "";
    return this.request(`/spaces/${enc(spaceId)}/objects/${enc(objectId)}/files${qs}`, {
      method: "POST",
      headers: { "Content-Type": contentType },
      body: bytes,
      signal,
    });
  }

  fileContentUrl(spaceId, fileId, { variant } = {}) {
    const q = variant ? `?variant=${enc(variant)}` : "";
    return `${this.base}/spaces/${enc(spaceId)}/files/${enc(fileId)}/content${q}`;
  }

  deleteFile(spaceId, fileId, { signal } = {}) {
    return this.request(`/spaces/${enc(spaceId)}/files/${enc(fileId)}`, { method: "DELETE", signal });
  }

  startProcess(body, { signal } = {}) {
    return this.request("/processes", { method: "POST", body, signal });
  }

  updateProcess(id, body = {}, { signal } = {}) {
    return this.request(`/processes/${enc(id)}/progress`, { method: "POST", body, signal });
  }

  finishProcess(id, body, { signal } = {}) {
    return this.request(`/processes/${enc(id)}/finish`, { method: "POST", body, signal });
  }

  async subscribe(path, body, handlers = {}, { signal, accountId } = {}) {
    const windowMap = new Map();
    let expectedAccount = accountId ?? null;
    let backoff = 250;

    const clearView = reason => {
      if (windowMap.size > 0) {
        windowMap.clear();
        handlers.onWindow?.([], { event: "cleared", reason });
      }
    };

    while (!signal?.aborted) {
      let auth;
      try {
        auth = await this.auth({ signal });
      } catch (err) {
        if (signal?.aborted || err?.name === "AbortError") return;
        await sleep(backoff, signal);
        backoff = Math.min(backoff * 2, 5000);
        continue;
      }
      if (!auth?.authorized) {
        clearView("unauthorized");
        try {
          if (auth?.revision) await this.auth({ wait: auth.revision, signal });
          else await sleep(backoff, signal);
        } catch (err) {
          if (signal?.aborted || err?.name === "AbortError") return;
          await sleep(backoff, signal);
        }
        backoff = Math.min(backoff * 2, 5000);
        continue;
      }
      if (expectedAccount === null) expectedAccount = auth.accountId ?? null;
      else if (auth.accountId && auth.accountId !== expectedAccount) {
        clearView("account_changed");
        handlers.onAccountChanged?.(auth.accountId);
        return;
      }

      let closedReason = null;
      try {
        const res = await fetch(`${this.base}${path}`, {
          method: "POST",
          headers: { "Content-Type": "application/json", Accept: "text/event-stream" },
          body: JSON.stringify(body),
          signal,
        });
        if (!res.ok) {
          if (res.status === 401) {
            clearView("unauthorized");
            continue;
          }
          const err = await readError(res);
          if (res.status >= 400 && res.status < 500 && res.status !== 408 && res.status !== 429) {
            throw err;
          }
          await sleep(backoff, signal);
          backoff = Math.min(backoff * 2, 5000);
          continue;
        }
        if (!res.body) throw new AnyError("SSE response missing body", { status: res.status });

        for await (const { event, data } of parseSSE(res.body)) {
          if (event === "ready") {
            backoff = 250;
            handlers.onReady?.();
          } else if (event === "snapshot") {
            backoff = 250;
            windowMap.clear();
            for (const doc of data.records ?? []) windowMap.set(doc.id, doc);
            handlers.onSnapshot?.(data);
            handlers.onWindow?.([...windowMap.values()], { event: "snapshot", frame: data });
          } else if (event === "changes") {
            const events = Array.isArray(data) ? data : [data];
            for (const ev of events) {
              for (const item of ev.added ?? []) windowMap.set(item.id, item.doc);
              for (const item of ev.updated ?? []) windowMap.set(item.id, item.doc);
              for (const item of ev.removed ?? []) windowMap.delete(item.id);
            }
            handlers.onChanges?.(events);
            handlers.onWindow?.([...windowMap.values()], { event: "changes", events });
          } else if (event === "closed") {
            closedReason = data?.reason || "closed";
            handlers.onClosed?.(closedReason);
            break;
          }
        }
      } catch (err) {
        if (signal?.aborted || err?.name === "AbortError") return;
        if (err instanceof AnyError || err instanceof SyntaxError) throw err;
        await sleep(backoff, signal);
        backoff = Math.min(backoff * 2, 5000);
        continue;
      }

      if (closedReason === "object_deleted") return;
      if (closedReason === "deauthorized") {
        clearView("deauthorized");
        continue;
      }
      await sleep(backoff, signal);
      backoff = Math.min(backoff * 2, 5000);
    }
  }

  subscribeObjects(spaceId, body, handlers, opts) {
    return this.subscribe(`/spaces/${enc(spaceId)}/objects/query/subscribe`, body, handlers, opts);
  }

  subscribeDataset(spaceId, objectId, dataset, body, handlers, opts) {
    return this.subscribe(
      `/spaces/${enc(spaceId)}/query/subscribe`,
      { objectId, dataset, ...body },
      handlers,
      opts,
    );
  }
}
