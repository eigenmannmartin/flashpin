"""Builds _site from site/, with the README from "Use case" up to "Development" in it."""
import hashlib
import html
import json
import os
import re
import shutil
import subprocess
import time
import urllib.request
from pathlib import Path

REPO = os.environ.get("GITHUB_REPOSITORY", "eigenmannmartin/flashpin")
CACHE = Path(".cache/site")
SUBCOMMANDS = {"install", "upgrade", "create", "apply", "delete", "get", "add", "config", "login", "accesskey", "user"}


def token():
    if t := os.environ.get("GH_TOKEN"):
        return t
    try:
        return subprocess.run(["gh", "auth", "token"], capture_output=True, text=True).stdout.strip()
    except FileNotFoundError:
        return ""


def api(path, body=None):
    req = urllib.request.Request(f"https://api.github.com/{path}", data=body and json.dumps(body).encode())
    req.add_header("Accept", "application/vnd.github+json")
    if t := token():
        req.add_header("Authorization", f"Bearer {t}")
    try:
        with urllib.request.urlopen(req, timeout=30) as resp:
            return resp.read().decode()
    except urllib.error.HTTPError as e:
        raise SystemExit(f"GitHub API {path}: {e}; without GH_TOKEN it allows 60 requests an hour")


def cached(name, fetch, max_age=None):
    file = CACHE / name
    if file.exists() and (max_age is None or time.time() - file.stat().st_mtime < max_age):
        return file.read_text()
    value = fetch()
    CACHE.mkdir(parents=True, exist_ok=True)
    file.write_text(value)
    return value


def latest(repo):
    return cached(f"latest-{repo.replace('/', '_')}", lambda: json.loads(api(f"repos/{repo}/releases/latest"))["tag_name"], 3600).strip()


def render(markdown):
    body = {"mode": "gfm", "context": REPO, "text": markdown}
    key = hashlib.sha256(json.dumps(body).encode()).hexdigest()[:16]
    return cached(f"readme-{key}.html", lambda: api("markdown", body))


def shell(code):
    """Colours commands, subcommands, flags and values; the prompt is CSS, so it isn't copied."""
    out, continued = [], False
    for line in code.split("\n"):
        words, seen = re.split(r"( +)", line), 0
        start = not continued and line.strip()
        for i, w in enumerate(words):
            if not w.strip():
                continue
            if w == "\\":
                words[i] = f'<span class="sh-cont">{w}</span>'
            elif start and seen == 0:
                words[i] = f'<span class="sh-cmd {w}">{w}</span>'
            elif w in SUBCOMMANDS:
                words[i] = f'<span class="sh-sub">{w}</span>'
            elif w.startswith("-"):
                flag, eq, value = w.partition("=")
                words[i] = f'<span class="sh-flag">{flag}</span>' + (f'=<span class="sh-val">{value}</span>' if eq else "")
            elif re.match(r"(oci|https?)://", html.unescape(w)) or re.match(r"v?\d+(\.\d+)+$", w) or "=" in w:
                words[i] = f'<span class="sh-val">{w}</span>'
            seen += 1
        line = "".join(words)
        out.append(f'<span class="sh-line">{line}</span>' if start else line)
        continued = line.rstrip().endswith("\\</span>")
    return "\n".join(out)


MOVE = ('<span class="move" aria-hidden="true">  # hdd '
        + "".join(f'<i style="animation-delay:{d}s">›</i>' for d in (0, 0.2, 0.4))
        + " <b>ssd</b></span>")


def focus(code):
    """Marks the claims annotation and the volumes of those claims, and shows them moving to flash."""
    lines = code.split("\n")
    text = [html.unescape(re.sub(r"<[^>]+>", "", line)) for line in lines]
    claims = next((re.search(r"/claims:\s*(.*)", t).group(1).split(",") for t in text if "/claims:" in t), [])
    keep = {i for i, t in enumerate(text) if "/claims:" in t}
    moved = []
    for i, t in enumerate(text):
        if not (item := re.match(r"(\s*)- name:", t)):
            continue
        end = i + 1
        while end < len(text) and len(text[end]) - len(text[end].lstrip()) > len(item.group(1)) + 1:
            end += 1
        claim = re.search(r"claimName:\s*([\w.-]+)", " ".join(text[i:end]))
        if claim and claim.group(1) in claims:
            keep.update(range(i, end))
            moved.append(next(r for r in range(i, end) if "claimName:" in text[r]))
    width = max((len(text[r]) for r in moved), default=0)
    for r in moved:
        lines[r] += " " * (width - len(text[r])) + MOVE
    return "\n".join(f'<span class="{"marked" if i in keep else "faded"}">{line}</span>' if line.strip() else line
                     for i, line in enumerate(lines))


def window(m):
    lang, code = m.group(1), m.group(2)
    if lang in ("shell", "bash"):
        code = shell(html.escape(html.unescape(re.sub(r"<[^>]+>", "", code)), quote=False))
    elif "/claims" in code:
        code = focus(code)
    title = "shell" if lang in ("shell", "bash") else lang
    return f'<div class="term"><div class="bar-top"><i></i><i></i><i></i>{title}</div><pre>{code}</pre></div>'


def main():
    version = latest(REPO)
    readme = Path("README.md").read_text()
    readme = readme[readme.index("## Use case"):readme.index("## Development")]
    # The install command uses the latest release.
    chart = f"oci://ghcr.io/{REPO.split('/')[0]}/charts/flashpin"
    readme = re.sub(re.escape(chart) + r"(?![\w/-])", lambda m: f"{m.group(0)} --version {version.lstrip('v')}", readme)

    body = render(readme)
    body = re.sub(r'href="(?!https?:|#|mailto:)([^"]+)"', rf'href="https://github.com/{REPO}/blob/main/\1"', body)
    body = re.sub(r'<div class="highlight highlight-source-(\w+)"[^>]*><pre[^>]*>(.*?)</pre></div>', window, body, flags=re.S)

    shutil.rmtree("_site", ignore_errors=True)
    shutil.copytree("site", "_site")
    page = Path("_site/index.html").read_text()
    page = re.sub(r"<!-- readme -->.*<!-- /readme -->", lambda _: body, page, flags=re.S)
    page = page.replace("<!-- version -->", f'<li><a href="https://github.com/{REPO}/releases/latest">{version}</a></li>')
    Path("_site/index.html").write_text(page)


main()
