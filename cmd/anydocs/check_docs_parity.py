"""Check cross-file parity between code/OpenAPI and docs/ + website/."""
import glob
import json
import os
import re
import sys

ROOT = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", ".."))


def norm_api_path(path):
    path = re.sub(r"\?.*$", "", path.strip().strip("`"))
    path = re.sub(r"\{[^}]+\}|:[a-zA-Z0-9_]+|<[^>]+>", ":X", path)
    return path


def gfm_slugs(path):
    counts = {}
    slugs = set()
    in_code = False
    with open(path, encoding="utf8") as fh:
        for line in fh:
            if line.strip().startswith(("```", "~~~")):
                in_code = not in_code
                continue
            if in_code:
                continue
            m = re.match(r"^#{1,6}\s+(.+?)\s*$", line)
            if not m:
                continue
            title = re.sub(r"`([^`]+)`", r"\1", m.group(1))
            title = re.sub(r"\[([^\]]+)\]\([^)]+\)", r"\1", title)
            base = re.sub(r"[^a-z0-9 _-]", "", title.lower()).replace(" ", "-")
            n = counts.get(base, 0)
            counts[base] = n + 1
            slugs.add(base if n == 0 else f"{base}-{n}")
    return slugs


def check_docs_links():
    errors = []
    link_re = re.compile(r"\[([^\]]+)\]\(([^)]+)\)")
    files = ["README.md", "CLAUDE.md"] + sorted(
        os.path.relpath(p, ROOT)
        for p in glob.glob(os.path.join(ROOT, "docs", "**", "*.md"), recursive=True)
    )
    slug_cache = {}
    for rel in files:
        full = os.path.join(ROOT, rel)
        with open(full, encoding="utf8") as fh:
            in_code = False
            for ln, line in enumerate(fh, 1):
                if line.strip().startswith(("```", "~~~")):
                    in_code = not in_code
                    continue
                if in_code:
                    continue
                stripped = re.sub(r"`[^`]+`", "", line)
                for _, tgt in link_re.findall(stripped):
                    if tgt.startswith(("http://", "https://", "mailto:", "any://")):
                        continue
                    file_part, _, frag = tgt.partition("#")
                    target = (
                        os.path.normpath(os.path.join(os.path.dirname(full), file_part))
                        if file_part
                        else full
                    )
                    if not os.path.exists(target):
                        errors.append(f"{rel}:{ln}: missing link target {tgt}")
                    elif frag:
                        if target not in slug_cache:
                            slug_cache[target] = gfm_slugs(target)
                        if frag not in slug_cache[target]:
                            errors.append(f"{rel}:{ln}: missing heading anchor #{frag} in {os.path.relpath(target, ROOT)}")
    return errors


def resolve_one(pattern):
    matches = sorted(glob.glob(os.path.join(ROOT, pattern)))
    if len(matches) != 1:
        raise RuntimeError(f"expected exactly 1 match for {pattern}, got {len(matches)}: {matches}")
    return matches[0]


def check_swagger_parity():
    errors = []
    swag_path = os.path.join(ROOT, "internal", "server", "docs", "swagger.json")
    with open(swag_path, encoding="utf8") as fh:
        swag = json.load(fh)
    base = swag.get("basePath", "")
    swag_routes = set()
    for path, methods in swag.get("paths", {}).items():
        for meth in methods:
            if meth.upper() in ("GET", "POST", "PUT", "PATCH", "DELETE"):
                full = (base.rstrip("/") + "/" + path.lstrip("/")) if base else path
                if not full.startswith("/v1") and not full.startswith("/ui"):
                    full = "/v1" + full
                swag_routes.add((meth.upper(), norm_api_path(full)))

    web_api_path = resolve_one("website/*-reference/http-api.md")
    web_api_rel = os.path.relpath(web_api_path, ROOT)
    with open(web_api_path, encoding="utf8") as fh:
        web_txt = fh.read()
    web_routes = set()
    for m in re.finditer(r"^\|\s*(GET|POST|PUT|PATCH|DELETE)\s*\|\s*`([^`]+)`", web_txt, re.M):
        p = m.group(2).strip()
        if p.startswith("…/"):
            errors.append(f"{web_api_rel}: truncated path {p} (use full /v1/... path)")
        web_routes.add((m.group(1), norm_api_path(p)))

    for meth, path in sorted(swag_routes - web_routes):
        errors.append(f"{web_api_rel}: missing Swagger route {meth} {path}")

    doc_api_path = os.path.join(ROOT, "docs", "03-api.md")
    with open(doc_api_path, encoding="utf8") as fh:
        doc_txt = fh.read()
    doc_routes = {
        (m.group(1), norm_api_path(m.group(2)))
        for m in re.finditer(r"\b(GET|POST|PUT|PATCH|DELETE)\s+(/v1/[a-zA-Z0-9_/:{}.<>-]+)", doc_txt)
    }
    doc_routes |= {
        (m.group(1), norm_api_path(m.group(2)))
        for m in re.finditer(r"^\|\s*(GET|POST|PUT|PATCH|DELETE)\s*\|\s*`?(/v1/[^`|\s]+)", doc_txt, re.M)
    }
    for meth, path in sorted(swag_routes - doc_routes):
        errors.append(f"docs/03-api.md: missing Swagger route {meth} {path}")
    return errors


def check_config_env_parity():
    errors = []
    cfg_envs = set()
    for path in glob.glob(os.path.join(ROOT, "internal", "config", "*.go")):
        if path.endswith("_test.go"):
            continue
        with open(path, encoding="utf8") as fh:
            for m in re.finditer(r'"(ANY_[A-Z0-9_]+)"', fh.read()):
                cfg_envs.add(m.group(1))

    web_cfg_path = resolve_one("website/*-reference/config.md")
    for path in (os.path.join(ROOT, "docs/05-config.md"), web_cfg_path):
        rel = os.path.relpath(path, ROOT)
        with open(path, encoding="utf8") as fh:
            txt = fh.read()
        for env in sorted(cfg_envs):
            if env not in txt:
                errors.append(f"{rel}: missing config env var {env}")
    return errors


def check_website_cards_and_indexes():
    errors = []
    cards_re = re.compile(r'<div class="cards">([\s\S]*?)</div>')
    for path in sorted(glob.glob(os.path.join(ROOT, "website", "**", "*.md"), recursive=True)):
        if "/dist/" in path or os.path.basename(path) == "README.md":
            continue
        rel = os.path.relpath(path, ROOT)
        with open(path, encoding="utf8") as fh:
            txt = fh.read()
        for block in cards_re.findall(txt):
            if "`" in block:
                errors.append(f"{rel}: raw backtick inside <div class=\"cards\"> (use <code>...</code>)")

    for sec in sorted(glob.glob(os.path.join(ROOT, "website", "[0-9][0-9]-*"))):
        if not os.path.isdir(sec):
            continue
        idx_path = os.path.join(sec, "index.md")
        if not os.path.exists(idx_path):
            errors.append(f"{os.path.relpath(sec, ROOT)}: missing index.md")
            continue
        with open(idx_path, encoding="utf8") as fh:
            idx_txt = fh.read()
        linked = set(re.findall(r'href="([a-z0-9_-]+\.html)"', idx_txt)) | set(
            re.findall(r"\]\(([a-z0-9_-]+\.html)\)", idx_txt)
        )
        for fname in sorted(os.listdir(sec)):
            if not fname.endswith(".md") or fname == "index.md" or fname.startswith("_"):
                continue
            html_name = fname[:-3] + ".html"
            if html_name not in linked:
                errors.append(f"{os.path.relpath(idx_path, ROOT)}: section page {html_name} is not linked from index.md")
    return errors


def main():
    errors = []
    errors.extend(check_docs_links())
    errors.extend(check_swagger_parity())
    errors.extend(check_config_env_parity())
    errors.extend(check_website_cards_and_indexes())
    if errors:
        for err in errors:
            print("PARITY ERROR:", err, file=sys.stderr)
        sys.exit(1)
    print("docs parity: OK")


if __name__ == "__main__":
    main()
