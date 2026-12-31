#!/usr/bin/env python3
"""Keep the documentation pages' contents list the same on every page, and their links working.

The site has no build step, so each page under website/docs/, and website/docs.html, carries its own
copy of the contents list. This script owns that list.

  python3 scripts/check_docs_pages.py          check (exit 1 if a page is stale or a link is dead)
  python3 scripts/check_docs_pages.py --write  rewrite the list, and the links to the pages before and after

To add a page: create it from an existing one, add it to PAGES, and run with --write.
"""
import pathlib
import re
import sys

ROOT = pathlib.Path(__file__).resolve().parent.parent
SITE = ROOT / "website"

PAGES = [
    ("Start", [("", "Overview"), ("install", "Install and first network"), ("files", "Publish and fetch files"),
               ("create", "Create a network"), ("join", "Join a network"), ("ai", "Run silt with AI")]),
    ("Understand", [("inside", "Inside a network"), ("aslan", "Aslan: the human layer"),
                    ("small-and-large", "Small and large networks"),
                    ("consensus", "Consensus"), ("cryptography", "Cryptography")]),
    ("Run", [("operate", "Run a node well"), ("caretaking", "Look after someone's file"),
             ("troubleshooting", "Troubleshooting")]),
    ("Look up", [("commands", "Commands and options"), ("api", "HTTP API"), ("words", "Words we use")]),
]
ORDER = [page for _, group in PAGES for page in group]


def path_of(slug):
    return SITE / "docs" / f"{slug}.html" if slug else SITE / "docs.html"


def url_of(slug):
    return f"/docs/{slug}" if slug else "/docs"


def contents(current):
    out = ['<aside class="toc" id="contents" aria-label="Documentation pages">']
    for title, group in PAGES:
        out.append(f"  <p>{title}</p>\n  <ul>")
        for slug, name in group:
            here = ' aria-current="page"' if slug == current else ""
            out.append(f'    <li><a href="{url_of(slug)}"{here}>{name}</a></li>')
        out.append("  </ul>")
    return "\n".join(out + ["</aside>"])


def around(current):
    i = [slug for slug, _ in ORDER].index(current)
    out = ['<div class="around">']
    if i > 0:
        out.append(f'  <a href="{url_of(ORDER[i-1][0])}">← {ORDER[i-1][1]}</a>')
    if i + 1 < len(ORDER):
        out.append(f'  <a class="next" href="{url_of(ORDER[i+1][0])}">{ORDER[i+1][1]} →</a>')
    return "\n".join(out + ["</div>"])


def between(text, name, body):
    start, end = f"<!-- {name} -->", f"<!-- /{name} -->"
    if text.count(start) != 1 or text.count(end) != 1:
        raise SystemExit(f"need exactly one {start} … {end}")
    return text[: text.index(start) + len(start)] + "\n" + body + "\n" + text[text.index(end):]


def target(url):
    """The file a link on this site opens, or None if the link leaves the site."""
    if not url.startswith("/") or url.startswith("//"):
        return None
    name = url.split("#")[0].split("?")[0].strip("/")
    for candidate in (SITE / name, SITE / f"{name}.html", SITE / name / "index.html"):
        if candidate.is_file():
            return candidate
    return SITE / (name or "index.html")


def main():
    write = "--write" in sys.argv[1:]
    problems = []
    for slug, _ in ORDER:
        page = path_of(slug)
        if not page.is_file():
            problems.append(f"{page.relative_to(ROOT)}: listed in PAGES, but missing")
            continue
        old = page.read_text()
        new = between(between(old, "contents", contents(slug)), "around", around(slug))
        if new != old and write:
            page.write_text(new)
        elif new != old:
            problems.append(f"{page.relative_to(ROOT)}: contents list is stale; run scripts/check_docs_pages.py --write")
    listed = {path_of(slug) for slug, _ in ORDER}
    for page in sorted((SITE / "docs").glob("*.html")):
        if page not in listed:
            problems.append(f"{page.relative_to(ROOT)}: not listed in PAGES")
    for page in sorted(SITE.rglob("*.html")):
        text = page.read_text()
        for url in re.findall(r"""(?:href|src)=["']([^"']+)["']""", text):
            file = page if url.startswith("#") else target(url)
            if file is None:
                continue
            where = page.relative_to(ROOT)
            if not file.is_file():
                problems.append(f"{where}: {url} opens nothing")
            elif "#" in url and url.split("#")[1] and not re.search(
                    r"""id=["']%s["']""" % re.escape(url.split("#")[1]), file.read_text()):
                problems.append(f"{where}: {url} has no such place on the page")
    # The top menu is the same on every page, so a visitor never loses a link by following one.
    menus = {}
    for page in sorted(SITE.rglob("*.html")):
        menu = re.search(r"(?s)<nav>.*?</nav>", page.read_text())
        menus.setdefault(menu.group(0) if menu else "", []).append(page)
    usual = max(menus, key=lambda menu: len(menus[menu]))
    for menu, pages in menus.items():
        if menu != usual:
            problems += [f"{page.relative_to(ROOT)}: its top menu differs from the other pages" for page in pages]
    # Links from the site to a file in this repository.
    for page in sorted(SITE.rglob("*.html")):
        for name in re.findall(r"nerolabs/silt/(?:blob/)?main/([^\"'#\s<]+)", page.read_text()):
            if not (ROOT / name).exists():
                problems.append(f"{page.relative_to(ROOT)}: links to {name}, which is not in the repository")
    for problem in problems:
        print(problem, file=sys.stderr)
    if not problems:
        print(f"{len(ORDER)} documentation pages, contents and links in order")
    return 1 if problems else 0


if __name__ == "__main__":
    sys.exit(main())
