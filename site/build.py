#!/usr/bin/env python3
"""Build the ContainerSplice static site (plain HTML and CSS, Python standard library only).

    python3 site/build.py [--out DIR] [--release]

Reads the hand-written page fragments in site/pages/*.html, wraps them in one layout (navigation, legal footer), renders
docs/language.md into instructions.html (so the instruction table cannot drift from the language reference), copies
site/static/ and writes everything to site/public/ (or --out). Nothing is fetched, nothing is published, no CNAME file is written.

--release  leave out the "draft" banner (only for the public site, from go-live on).
"""
import argparse
import hashlib
import html
import re
import shutil
import sys
from pathlib import Path

SITE = Path(__file__).resolve().parent
ROOT = SITE.parent
LANGUAGE_MD = ROOT / "docs" / "language.md"
# Original marketing assets stay the source of truth; copy bytes without edits.
MARKETING_ASSETS = {
    "logo-header-240.png": ROOT / "marketing/branding/logo-header-240.png",
    "logo-header-360.png": ROOT / "marketing/branding/logo-header-360.png",
    "logo-header-540.png": ROOT / "marketing/branding/logo-header-540.png",
    "logo-header-1080.png": ROOT / "marketing/branding/logo-header-1080.png",
    "logo-header-2160.png": ROOT / "marketing/branding/logo-header-2160.png",

    "nav-local.png": ROOT / "marketing/images/nav-local.png",
    "nav-pipeline.png": ROOT / "marketing/images/nav-pipeline.png",
    "nav-safety.png": ROOT / "marketing/images/nav-safety.png",

    "files-to-image.png": ROOT / "marketing/images/files-to-image.png",
    "what-changes.png": ROOT / "marketing/images/what-changes.png",
    "cicd-workflow.png": ROOT / "marketing/images/cicd-workflow.png",
    "benefits-at-a-glance.png": ROOT / "marketing/images/benefits-at-a-glance.png",
}

# (slug, navigation label). The slug is the file name without .html.
PAGES = [
    ("index", "Home"),
    ("instructions", "Instructions"),
    ("never", "Will never do"),
    ("safety", "Safety"),
    ("install", "Install and status"),
    ("verify", "Verify a release"),
    ("privacy", "Privacy"),
]

DOCKER_DISCLAIMER = (
    "Docker and the Docker logo are trademarks or registered trademarks of Docker, Inc. in the United States and/or other "
    "countries. ContainerSplice is not affiliated with, sponsored by, or endorsed by Docker, Inc."
)
OTHER_MARKS = (
    "Podman, Buildah, Kubernetes, Cloud Foundry, Google, AWS and Red Hat are named only to describe interoperability; "
    "they are trademarks of their respective owners and ContainerSplice is not affiliated with them."
)
LICENSE_LINE = "ContainerSplice is open-source software under the Apache License 2.0, provided as is, without warranty."
PRIVACY_LINE = (
    "This site sets no cookies, runs no analytics and loads no resources from other servers. The hosting (Amazon CloudFront) "
    "keeps standard access logs, including IP addresses, for operating and protecting the service."
)
DRAFT_BANNER = (
    '<p class="draft" role="note"><strong>Draft.</strong> This text has not been reviewed by legal or marketing and is not published. '
    "Do not link to it.</p>"
)


# ---------------------------------------------------------------- small markdown subset (enough for docs/language.md)

class MarkdownError(ValueError):
    pass


def slugify(text, seen):
    s = re.sub(r"[^a-z0-9 -]", "", re.sub(r"<[^>]+>", "", text).lower().replace("`", "")).strip().replace(" ", "-")
    s = re.sub(r"-+", "-", s) or "section"
    base, n = s, 1
    while s in seen:
        n += 1
        s = "%s-%d" % (base, n)
    seen.add(s)
    return s


def inline(text):
    """Escape HTML and render `code`, **bold** and *italic*. Code spans are protected from the other rules."""
    out, pos = [], 0
    for m in re.finditer(r"`([^`]+)`", text):
        out.append(_emphasis(html.escape(text[pos:m.start()], quote=False)))
        out.append("<code>%s</code>" % html.escape(m.group(1), quote=False))
        pos = m.end()
    out.append(_emphasis(html.escape(text[pos:], quote=False)))
    return "".join(out)


def _emphasis(s):
    s = re.sub(r"\*\*(?=\S)(.+?)(?<=\S)\*\*", r"<strong>\1</strong>", s)
    return re.sub(r"(?<![\w*])\*(?=[^\s*])(.+?)(?<=[^\s*])\*(?![\w*])", r"<em>\1</em>", s)


def split_row(line):
    cells, cur, in_code = [], [], False
    line = line.strip()
    if line.startswith("|"):
        line = line[1:]
    if line.endswith("|"):
        line = line[:-1]
    for ch in line:
        if ch == "`":
            in_code = not in_code
        if ch == "|" and not in_code:
            cells.append("".join(cur).strip())
            cur = []
        else:
            cur.append(ch)
    cells.append("".join(cur).strip())
    return cells


LIST_RE = re.compile(r"^(\s*)([-*]|\d+\.)\s+(.*)$")
TABLE_SEP_RE = re.compile(r"^\|?\s*:?-{3,}:?\s*(\|\s*:?-{3,}:?\s*)*\|?\s*$")


def md_to_html(text, first_heading_level=1):
    lines = text.split("\n")
    out, seen_ids, i = [], set(), 0

    def is_block_start(idx):
        ln = lines[idx]
        return (ln.startswith("```") or re.match(r"^#{1,6}\s", ln) or LIST_RE.match(ln)
                or (ln.startswith("|") and idx + 1 < len(lines) and TABLE_SEP_RE.match(lines[idx + 1])))

    while i < len(lines):
        ln = lines[i]
        if not ln.strip():
            i += 1
        elif ln.startswith("```"):
            i += 1
            buf = []
            while i < len(lines) and not lines[i].startswith("```"):
                buf.append(lines[i])
                i += 1
            if i >= len(lines):
                raise MarkdownError("unterminated code fence")
            i += 1
            out.append("<pre><code>%s</code></pre>" % html.escape("\n".join(buf), quote=False))
        elif re.match(r"^#{1,6}\s", ln):
            level = len(ln) - len(ln.lstrip("#"))
            title = ln[level:].strip()
            hid = slugify(inline(title), seen_ids)
            out.append('<h%d id="%s">%s</h%d>' % (level, hid, inline(title), level))
            i += 1
        elif ln.startswith("|") and i + 1 < len(lines) and TABLE_SEP_RE.match(lines[i + 1]):
            head = split_row(ln)
            i += 2
            rows = []
            while i < len(lines) and lines[i].startswith("|"):
                row = split_row(lines[i])
                if len(row) != len(head):
                    raise MarkdownError("table row with %d cells, header has %d: %r" % (len(row), len(head), lines[i][:60]))
                rows.append(row)
                i += 1
            out.append('<div class="table-wrap"><table><thead><tr>%s</tr></thead><tbody>%s</tbody></table></div>' % (
                "".join("<th scope=\"col\">%s</th>" % inline(c) for c in head),
                "".join("<tr>%s</tr>" % "".join("<td>%s</td>" % inline(c) for c in r) for r in rows)))
        elif LIST_RE.match(ln):
            m = LIST_RE.match(ln)
            tag = "ol" if m.group(2)[0].isdigit() else "ul"
            items = []
            while i < len(lines) and lines[i].strip():
                m = LIST_RE.match(lines[i])
                if m and not m.group(1):
                    items.append([m.group(3)])
                elif m:
                    raise MarkdownError("nested lists are not supported (line %d); flatten them in docs/language.md" % (i + 1))
                elif lines[i].startswith(" ") and items:
                    items[-1].append(lines[i].strip())
                else:
                    break
                i += 1
            out.append("<%s>%s</%s>" % (tag, "".join("<li>%s</li>" % inline(" ".join(it)) for it in items), tag))
        else:
            buf = []
            while i < len(lines) and lines[i].strip() and not (buf and is_block_start(i)):
                buf.append(lines[i].strip())
                i += 1
            out.append("<p>%s</p>" % inline(" ".join(buf)))
    return "\n".join(out)


# ---------------------------------------------------------------- layout

LAYOUT = """<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>{title}</title>
<meta name="description" content="{description}">
<meta property="og:type" content="website">
<meta property="og:site_name" content="ContainerSplice">
<meta property="og:title" content="{title}">
<meta property="og:description" content="{description}">
<meta property="og:url" content="{url}">
<meta property="og:image" content="{site_url}files-to-image.png">
<meta property="og:image:width" content="1774">
<meta property="og:image:height" content="887">
<meta property="og:image:alt" content="Local files and CI artifacts flow into ContainerSplice, which assembles a container image.">
<meta name="twitter:card" content="summary_large_image">
<link rel="stylesheet" href="{root}style.css">
</head>
<body>
<!-- Generated by site/build.py from site/pages/{src}. Edit the source, not this file. -->
<a class="skip" href="#main">Skip to content</a>
<header>
<p class="brand"><a href="{root}index.html"><img src="{root}logo-header-540.png" srcset="{root}logo-header-240.png 240w, {root}logo-header-360.png 360w, {root}logo-header-540.png 540w, {root}logo-header-1080.png 1080w, {root}logo-header-2160.png 2160w" sizes="(min-width: 2000px) 540px, (min-width: 1400px) 360px, (min-width: 1000px) 270px, (min-width: 700px) 180px, 120px" alt="ContainerSplice" width="2160" height="720"></a></p>
<nav aria-label="Main">
{nav}
<a href="https://github.com/D41a14n/ContainerSplice">GitHub</a>
</nav>
</header>
<main id="main">
{banner}{body}
</main>
<footer>
<p>{license} Source code: <a href="https://github.com/D41a14n/ContainerSplice">github.com/D41a14n/ContainerSplice</a>.</p>
<p>{docker}</p>
<p>{marks}</p>
<p>{privacy} <a href="{root}privacy.html">Privacy note</a>.</p>
</footer>
</body>
</html>
"""


def read_fragment(path):
    text = path.read_text(encoding="utf-8")
    meta = dict(re.findall(r"<!--\s*(title|description):\s*(.*?)\s*-->", text))
    body = re.sub(r"<!--\s*(title|description):.*?-->\s*", "", text)
    if "title" not in meta or "description" not in meta:
        raise SystemExit("%s: needs <!-- title: ... --> and <!-- description: ... --> comments" % path)
    return meta, body.strip()


def nav_html(current, root):
    items = []
    for slug, label in PAGES:
        if slug == current:
            items.append('<a href="%s%s.html" aria-current="page">%s</a>' % (root, slug, html.escape(label)))
        else:
            items.append('<a href="%s%s.html">%s</a>' % (root, slug, html.escape(label)))
    return "\n".join(items)


def strip_comments(page):
    """Removes every HTML comment, so draft notes in page sources never ship. Code samples are escaped (&lt;!--), so
    only real comments match."""
    return re.sub(r"[ \t]*<!--.*?-->[ \t]*\n?", "", page, flags=re.S)


# Absolute address of the public site, for link previews (Open Graph); previews need absolute URLs.
SITE_URL = "https://beta.containersplice.org/"


def render(slug, src, meta, body, release, root=""):
    url = SITE_URL if slug == "index" else SITE_URL + slug + ".html"
    return strip_comments(LAYOUT.format(url=url, site_url=SITE_URL,
        title=html.escape(meta["title"] if slug == "index" else meta["title"] + " | ContainerSplice"),
        description=html.escape(meta["description"]), root=root, src=src, nav=nav_html(slug, root),
        banner="" if release else DRAFT_BANNER + "\n", body=body, license=html.escape(LICENSE_LINE),
        docker=html.escape(DOCKER_DISCLAIMER), marks=html.escape(OTHER_MARKS), privacy=html.escape(PRIVACY_LINE)))


def instructions_body():
    if not LANGUAGE_MD.is_file():
        raise SystemExit("docs/language.md not found (expected at %s)" % LANGUAGE_MD)
    raw = LANGUAGE_MD.read_text(encoding="utf-8")
    digest = hashlib.sha256(raw.encode("utf-8")).hexdigest()[:12]
    try:
        body = md_to_html(raw)
    except MarkdownError as e:
        raise SystemExit("docs/language.md cannot be rendered: %s" % e)
    note = ('<p class="meta">This page is generated from <code>docs/language.md</code> (content hash %s) each time the site is built, '
            "so it always matches the language reference in the repository. It is the reference itself, not a summary.</p>" % digest)
    # Put the note right after the page's h1.
    body = re.sub(r"(</h1>)", r"\1\n" + note.replace("\\", "\\\\"), body, count=1)
    return body


def build(out, release=False):
    out = Path(out)
    if out.exists():
        shutil.rmtree(out)
    out.mkdir(parents=True)
    written = []
    for slug, _label in PAGES:
        if slug == "instructions":
            meta = {"title": "Supported instructions", "description":
                    "Which Dockerfile instructions ContainerSplice supports, plans, or rejects, generated from the language reference."}
            body, src = instructions_body(), "(generated from docs/language.md)"
        else:
            meta, body = read_fragment(SITE / "pages" / (slug + ".html"))
            src = slug + ".html"
        (out / (slug + ".html")).write_text(render(slug, src, meta, body, release), encoding="utf-8")
        written.append(slug + ".html")
    meta, body = read_fragment(SITE / "pages" / "404.html")
    (out / "404.html").write_text(render("404", "404.html", meta, body, release, root="/"), encoding="utf-8")
    written.append("404.html")
    for f in sorted((SITE / "static").iterdir()):
        if f.is_file():
            shutil.copyfile(f, out / f.name)
            written.append(f.name)
    for name, source in MARKETING_ASSETS.items():
        shutil.copyfile(source, out / name)
        written.append(name)
    return written


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.split("\n")[0])
    ap.add_argument("--out", default=str(SITE / "public"))
    ap.add_argument("--release", action="store_true", help="omit the draft banner")
    args = ap.parse_args(argv)
    files = build(args.out, args.release)
    print("built %d files into %s" % (len(files), args.out))
    return 0


if __name__ == "__main__":
    sys.exit(main())
