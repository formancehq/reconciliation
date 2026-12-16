#!/usr/bin/env python3
"""Check the repository's Markdown: local links, anchors, and the rules of
current-behavior pages. Run it from anywhere inside the repository.

The current-behavior pages are the ones docs/technical/README.md lists under
"Current behavior". docs/archive is not maintained, so its links are skipped.
Exit status: 0 when nothing fails, 1 otherwise. "review" lines never fail.
"""

import pathlib
import re
import subprocess
import sys
import urllib.parse

FAIL = {
    "date": re.compile(r"\b20\d\d-\d\d-\d\d\b"),
    "ticket key": re.compile(r"\b(?:EN|PROD)-\d+\b"),
    "status emoji": re.compile("[✅❌⏳⚠\U0001f6a7\U0001f534\U0001f7e0\U0001f7e1\U0001f7e2]"),
}
REVIEW = re.compile(
    r"\b(?:no longer|used to|previously|formerly|prototype|since then|until (?:now|then|recently)"
    r"|not yet|was (?:removed|retired|fixed)|were (?:removed|retired|fixed))\b",
    re.I,
)


def blank(match):
    """Erase a match but keep its line breaks, so line numbers stay true."""
    return re.sub(r"[^\n]", " ", match[0])


def without_fences(text):
    return re.sub(r"^[ \t]*(```|~~~).*?^[ \t]*\1[^\n]*$", blank, text, flags=re.S | re.M)


def without_code(text):
    return re.sub(r"(`+)(?!`).+?(?<!`)\1(?!`)", blank, without_fences(text))


def anchors(path):
    text = without_fences(path.read_text(encoding="utf-8"))
    found = set(re.findall(r'<a (?:id|name)="([^"]+)"', text))
    seen = {}
    for match in re.finditer(r"^#{1,6}[ \t]+(.*?)[ \t]*#*$", text, re.M):
        title = re.sub(r"\[([^\]]*)\]\([^)]*\)", r"\1", match[1])
        slug = re.sub(r"[^\w\- ]", "", title.lower()).replace(" ", "-")
        count = seen.get(slug, 0)
        seen[slug] = count + 1
        found.add(f"{slug}-{count}" if count else slug)
    return found


def line_of(text, offset):
    return text.count("\n", 0, offset) + 1


def check_links(root, name, cache):
    path = root / name
    text = without_code(path.read_text(encoding="utf-8"))
    for match in re.finditer(r"\]\(\s*<?([^)\s>]+)", text):
        url = match[1]
        if re.match(r"[a-z][a-z0-9+.-]*:|//", url, re.I):
            continue
        target, _, anchor = url.partition("#")
        dest = (path.parent / urllib.parse.unquote(target)).resolve() if target else path
        where = f"{name}:{line_of(text, match.start())}"
        if not dest.exists():
            yield f"{where}: missing file: {url}"
        elif anchor and dest.suffix == ".md":
            if dest not in cache:
                cache[dest] = anchors(dest)
            if urllib.parse.unquote(anchor) not in cache[dest]:
                yield f"{where}: missing anchor: {url}"


def current_pages(root):
    index = root / "docs/technical/README.md"
    section = re.search(r"^## Current behavior$(.*?)(?=^## |\Z)", index.read_text(encoding="utf-8"), re.S | re.M)
    pages = re.findall(r"^\| \[[^\]]+\]\(\./([^)#]+\.md)\)", section[1], re.M) if section else []
    if not pages:
        sys.exit('docs/technical/README.md lists no page under "Current behavior"')
    return [f"docs/technical/{page}" for page in pages]


def main():
    git = lambda *args: subprocess.run(["git", *args], check=True, capture_output=True, text=True).stdout
    root = pathlib.Path(git("rev-parse", "--show-toplevel").strip())
    listed = git("-C", str(root), "ls-files", "-z", "--cached", "--others", "--exclude-standard", "--", "*.md")
    names = [n for n in listed.split("\0") if n and (root / n).exists() and not n.startswith("docs/archive/")]

    failures, reviews, cache = [], [], {}
    for name in names:
        failures += check_links(root, name, cache)
    pages = current_pages(root)
    for name in pages:
        if not (root / name).exists():
            continue  # already reported as a broken link of the index
        for number, line in enumerate(without_code((root / name).read_text(encoding="utf-8")).split("\n"), 1):
            for label, pattern in FAIL.items():
                failures += [f"{name}:{number}: {label}: {m[0]}" for m in pattern.finditer(line)]
            reviews += [f"{name}:{number}: review: {m[0]}" for m in REVIEW.finditer(line)]

    print(*reviews, *failures, sep="\n")
    print(f"{len(names)} files, {len(pages)} current-behavior pages: {len(failures)} failures, {len(reviews)} to review")
    return 1 if failures else 0


if __name__ == "__main__":
    sys.exit(main())
