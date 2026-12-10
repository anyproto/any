---
title: Quickstart
description: Install `any`, create an account, run the server, and make your first space, object, query, and live subscription — from curl, the CLI, JavaScript, Python, Android, iOS, or the `anyrt` runtime.
order: 0
---
# Quickstart

Five minutes from nothing to a live subscription. Every path below drives the same local HTTP server; pick the client you will actually use.

## The shape of every quickstart

<svg class="figure" viewBox="0 0 760 172" role="img" aria-label="Six quickstart steps: any init creates the account, any run starts the local server, POST /v1/spaces creates a space, POST /objects creates an object, POST /objects/query returns a snapshot, and POST /objects/query/subscribe streams live deltas.">
<style>
.fig8 .box{fill:var(--bg1);stroke:var(--line2);stroke-width:1}
.fig8 .mod{fill:var(--bg1);stroke:var(--accent);stroke-width:1}
.fig8 .t{font:600 13px var(--sans);fill:var(--fg);text-anchor:middle}
.fig8 .e{font:400 11px var(--mono);fill:var(--fg3);text-anchor:middle}
.fig8 .a{stroke:var(--fg3);stroke-width:1;fill:none}
.fig8 .h{fill:var(--fg3)}
</style>
<g class="fig8">
<defs><marker id="fig8-arrow" viewBox="0 0 8 8" refX="7" refY="4" markerWidth="8" markerHeight="8" orient="auto"><path class="h" d="M0 0 L8 4 L0 8 z"/></marker></defs>
<rect class="box" x="12" y="12" width="220" height="54" rx="8"/>
<text class="t" x="122" y="34">1. any init</text><text class="e" x="122" y="53">create account</text>
<path class="a" d="M232 39 H268" marker-end="url(#fig8-arrow)"/>
<rect class="box" x="270" y="12" width="220" height="54" rx="8"/>
<text class="t" x="380" y="34">2. any run</text><text class="e" x="380" y="53">local server :2046</text>
<path class="a" d="M490 39 H526" marker-end="url(#fig8-arrow)"/>
<rect class="box" x="528" y="12" width="220" height="54" rx="8"/>
<text class="t" x="638" y="34">3. POST /v1/spaces</text><text class="e" x="638" y="53">create a space</text>

<path class="a" d="M638 66 V86 H122 V104" marker-end="url(#fig8-arrow)"/>

<rect class="box" x="12" y="106" width="220" height="54" rx="8"/>
<text class="t" x="122" y="128">4. POST …/objects</text><text class="e" x="122" y="147">create an object</text>
<path class="a" d="M232 133 H268" marker-end="url(#fig8-arrow)"/>
<rect class="box" x="270" y="106" width="220" height="54" rx="8"/>
<text class="t" x="380" y="128">5. POST …/objects/query</text><text class="e" x="380" y="147">indexed snapshot</text>
<path class="a" d="M490 133 H526" marker-end="url(#fig8-arrow)"/>
<rect class="mod" x="528" y="106" width="220" height="54" rx="8"/>
<text class="t" x="638" y="128">6. POST …/subscribe</text><text class="e" x="638" y="147">snapshot + live deltas</text>
</g>
</svg>

1. **Install** the binary and create an account. The mnemonic prints once — back it up.
2. **Run** the server: `any run` listens on `http://127.0.0.1:2046`.
3. **Create a space** — the unit of sharing and encryption.
4. **Create an object** with its type and a name.
5. **Query** the space's `objects` storage collection — an indexed read on your disk.
6. **Subscribe** — the same query, plus `added` / `updated` / `removed` frames over SSE for as long as the connection is open.

Everything you write is on your machine the moment the request returns; sync to other devices and members happens in the background ([Local-first](../understanding/local-first.html)).

## Before you start

```sh
export ANY_DATA_DIR="$HOME/.any-demo"
any init                     # prints the mnemonic to stderr — save it
any run                      # foreground; leave it running in this terminal
any status                   # in another terminal (with ANY_DATA_DIR set): {"status":"ok", …}
```

> **Note.** A binary with no network configured joins the **production** any-sync network. To experiment without touching it, point `ANY_NETWORK_NODECONF_PATH` at a staging or local nodeconf first — see [Networks](networks.html).

## Pick a client

<div class="cards">
<a href="install.html"><strong>Install</strong><span>Get the binary and create an account.</span></a>
<a href="networks.html"><strong>Networks</strong><span>Pick production, staging, or an isolated placeholder before first run.</span></a>
<a href="curl.html"><strong>curl</strong><span>Space → object → query → subscribe with raw HTTP.</span></a>
<a href="cli.html"><strong>CLI</strong><span>The same flow with the <code>any</code> command.</span></a>
<a href="javascript.html"><strong>JavaScript</strong><span>fetch, ReadableStream, and SSE frames.</span></a>
<a href="starters.html"><strong>Starter apps &amp; JS helper</strong><span>Reusable <code>any.mjs</code> client, live notes web app, and Node chat bot.</span></a>
<a href="python.html"><strong>Python</strong><span>Standard library only.</span></a>
<a href="android.html"><strong>Android</strong><span>Embed the server with any.aar.</span></a>
<a href="ios.html"><strong>iOS</strong><span>Embed the server with any.xcframework.</span></a>
<a href="anyrt.html"><strong>anyrt</strong><span>Run the companion agent runtime and schedule a program.</span></a>
</div>
