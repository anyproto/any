---
title: Connectors & credentials
description: Built-in service connectors for GitHub, Linear, Google Workspace, and more — backed by host-side secret injection and zero-token PKCE OAuth.
order: 60
aliases:
  - /agents/connectors.html
  - "/programs/credentials.html -> #credentials-and-secret-injection"
---
# Connectors & credentials

Connectors are tool programs in the `connectors` overlay wrapping external APIs without ever exposing keys or OAuth tokens to guest Python code or LLM traces.

## Available connectors

| Program | Mode & coverage |
|---|---|
| `linear@v1` | Issues, search, writes (`create_issue`, `update_issue`, `create_comment`), `gql()` escape hatch |
| `github@v1` | Issues, PRs, commits, repos, files, notifications; `request()` pinned to `api.github.com` |
| `googleAuth@v1` | Shared Google consent (`connect`, `status`, `disconnect`) covering all four Google connectors |
| `gmail@v1`, `gmailSync@v1` | Read-only Gmail search/threads + space backfill (`mailbox` / `email_messages`, scope `email`) |
| `googleCalendar@v1` | Read-only calendars, events, upcoming agenda, incremental sync tokens |
| `googleDrive@v1`, `googleSheets@v1` | Read-only Meet transcripts / Doc exports (`googleDrive`) and ranges/headers (`googleSheets`) |
| `granola@v1`, `attio@v1`, `figma@v1`, `intercom@v1` | Read-only integrations for AI meeting notes, CRM, design metadata/comments, and support articles |

Connectors follow upstream field naming (`html_url`, etc.) and return `{ok, …}` or `{ok: False, error}` with setup instructions rather than tracebacks:

```python
ln = use("connectors:linear@v1")
ln.my_issues()
gh = use("connectors:github@v1")
gh.get_issue("anyproto", "any", 42)
```

`gmailSync@v1` syncs mailboxes into space `email_messages` records using bounded self-chaining `once` triggers for initial backfills, cooperative `fuel.state` checkpoints, and incremental `history.list` crons (`_gmailSync` skill guides initial scope confirmation).

## Credentials and secret injection

Guest code attaches `credential: {ref, header, prefix?, about?}` to an `http.*` call. The host records the canonical request *before* looking up and injecting the secret header:

```python
_CRED = {"ref": "connector.key.github", "header": "Authorization", "prefix": "Bearer ",
         "about": {"label": "GitHub personal access token",
                   "hosts": ["api.github.com"],
                   "help": "https://github.com/settings/tokens?type=beta"}}

@span(kind="getter")
def whoami():
    """The token's user → {ok, login, html_url}."""
    r = http.get("https://api.github.com/user", credential=_CRED)
    d = r.json()
    return {"ok": r.status == 200, "login": d.get("login"), "html_url": d.get("html_url")}
```

- **Two ref namespaces:** static secrets (`llm.key.<provider>`, open-ended `connector.key.<name>`) and managed OAuth (`connector.oauth.<provider>`, auto-refreshed within a 120 s expiry margin).
- **Synced store (`agent_secrets` on `bao/secrets/v1`):** Encrypted with the space key across your devices so keys entered on mobile reach desktop runtimes immediately. Missing or rejected (`401` / invalid-key `400`) refs post an interactive `credential_request` card in chat (and raise `SecretMissing`).
- **Read guard:** Guest HTTP calls mentioning `_agent_secrets` or the secrets object fail pre-execution (`forbidden`), `config.get` blocks key namespaces, and environment variables are ignored.
- **Credentialed redirects:** Without explicit `redirects`, 3xx replies return as data; with a redirect count, the host follows **same-origin hops only** when a credential is attached (cross-origin 3xx responses return unfollowed).

> **Why it matters.** Structural redaction before execution and host-side header injection ensure secrets never enter guest memory, trace logs, or prompt context — even in agent-authored programs.

### Seeding from `.connectors.env`

Place `.connectors.env` next to `anybao.toml` (or pass `--secrets-file <path>`):

```ini
llm.key.anthropic=sk-ant-…
connector.key.linear=lin_api_…
connector.key.github=github_pat_…
connector.key.granola=            # empty value deletes the stored secret
```

At `anyrt serve` startup, non-empty values bootstrap or rotate stored rows, empty entries delete them (`anyrt run` applies seeds transiently for that single run). Hard file overrides take precedence over stored secrets, which take precedence over embedder soft defaults.

### Zero-token OAuth (`oauth.*`)

OAuth grants (such as `googleAuth@v1`) run native-app authorization-code + PKCE S256 over a loopback listener via `oauth.connect`, `oauth.status`, and `oauth.disconnect`:

- No access token, refresh token (`connector.oauth.google.refresh`), or consent URL ever enters guest code or trace files (`connector.oauth.google` shares one consent incrementally across Gmail, Calendar, Drive, and Sheets).
- `oauth.connect` blocks up to `min(timeout | 120 s, 300 s)` and keeps its loopback receiver open for 5 minutes — invoke only in interactive turns, never from cron.
- Host renewal emits an `oauth.refresh` trace record ahead of the served HTTP call (`oauth_reconsent_required` on revoked grants). Note that deleting `connector.oauth.google.refresh=` via `.connectors.env` removes only the local grant; call `disconnect()` to revoke upstream.
