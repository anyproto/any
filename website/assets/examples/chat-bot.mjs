// Zero-dependency live chat + search bot over Any's HTTP/SSE API.
// Run with Node 18+: node chat-bot.mjs   (or SPACE_ID=<id> node chat-bot.mjs)
import { pathToFileURL } from "node:url";
import { AnyClient } from "./any.mjs";

export async function handleMessage(any, spaceId, chatId, msg, { botName = "demo-bot" } = {}) {
  if (!msg || msg.agent || !msg.text?.trim()) return false;
  const text = msg.text.trim();
  const procId = `bot-${msg.id.replace(/[^A-Za-z0-9._-]/g, "").slice(-24) || Date.now()}`;
  await any.startProcess({
    id: procId,
    kind: "agent",
    title: "Replying in chat",
    scope: "space",
    spaceId,
  });

  try {
    await any.sendChat(spaceId, chatId, {
      text: "Thinking…",
      replyToMessageId: msg.id,
      agent: { name: botName, done: false },
    });

    let reply;
    if (text.startsWith("/search ")) {
      const q = text.slice(8).trim();
      const res = await any.search(spaceId, q, { limit: 5 });
      const hits = res.hits || [];
      reply = hits.length
        ? `Search results for "${q}" (${res.mode}):\n` +
          hits.map(h => `- [${h.scope}] ${h.data.replaceAll("\n", " ").slice(0, 140)}`).join("\n")
        : `No hits for "${q}".`;
    } else {
      reply = `Echo: ${text}\n\nTip: send \`/search <query>\` to search this space.`;
    }

    await any.sendChat(spaceId, chatId, {
      text: reply,
      replyToMessageId: msg.id,
      agent: { name: botName, done: true },
    });
    await any.finishProcess(procId, { status: "done" });
    return true;
  } catch (err) {
    await any.finishProcess(procId, {
      status: "failed",
      error: { message: err.message || "failed" },
    }).catch(() => {});
    throw err;
  }
}

async function main() {
  const any = new AnyClient(process.env.ANY_API_URL || "http://127.0.0.1:2046/v1");
  const auth = await any.auth();
  if (!auth.authorized) {
    throw new Error("Server has no active account — run `any init` and `any run` first");
  }

  let spaceId = process.env.SPACE_ID;
  if (!spaceId) {
    const space = await any.createSpace("Bot Demo");
    spaceId = space.id;
  }
  const { rootId: chatId } = await any.ensureGeneralChat(spaceId);
  console.log(`Bot listening on space ${spaceId}, chat ${chatId}`);
  console.log(`Test it in another terminal:\n  any chat send ${spaceId} ${chatId} --text "/search hello"`);

  const stop = new AbortController();
  for (const sig of ["SIGINT", "SIGTERM"]) process.on(sig, () => stop.abort());

  const seen = new Set();
  let queue = Promise.resolve();

  await any.subscribeDataset(
    spaceId,
    chatId,
    "chat_messages",
    { sort: ["-_ver.id", "-id"], limit: 20 },
    {
      onSnapshot(frame) {
        for (const row of frame.records ?? []) seen.add(row.id);
      },
      onChanges(events) {
        for (const ev of events) {
          for (const item of ev.added ?? []) {
            if (seen.has(item.id)) continue;
            seen.add(item.id);
            queue = queue
              .then(() => handleMessage(any, spaceId, chatId, item.doc))
              .catch(err => console.error("handleMessage failed:", err));
          }
        }
      },
    },
    { signal: stop.signal, accountId: auth.accountId },
  );
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  main().catch(err => {
    console.error(err);
    process.exitCode = 1;
  });
}
