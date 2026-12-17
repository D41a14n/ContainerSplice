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


INLINE_RE = re.compile(r"`([^`]+)`")
# Blog posts only (links=True): ![alt](src) and [text](href). docs/language.md keeps its links as plain text.
INLINE_LINKS_RE = re.compile(r"`([^`]+)`|(!?)\[([^\]]+)\]\(((?:[^()\s]|\([^()\s]*\))+)\)")


def inline(text, links=False):
    """Escape HTML and render `code`, **bold** and *italic*; with links=True also [text](href) and ![alt](src).
    Code spans are protected from the other rules."""
    out, pos = [], 0
    for m in (INLINE_LINKS_RE if links else INLINE_RE).finditer(text):
        out.append(_emphasis(html.escape(text[pos:m.start()], quote=False)))
        if m.group(1) is not None:
            out.append("<code>%s</code>" % html.escape(m.group(1), quote=False))
        elif m.group(2):
            out.append('<img src="%s" alt="%s" loading="lazy">' % (html.escape(m.group(4)), html.escape(m.group(3))))
        else:
            out.append('<a href="%s">%s</a>' % (html.escape(m.group(4)), _emphasis(html.escape(m.group(3), quote=False))))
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


def md_to_html(text, first_heading_level=1, links=False):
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
            out.append('<h%d id="%s">%s</h%d>' % (level, hid, inline(title, links), level))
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
            out.append("<%s>%s</%s>" % (tag, "".join("<li>%s</li>" % inline(" ".join(it), links) for it in items), tag))
        else:
            buf = []
            while i < len(lines) and lines[i].strip() and not (buf and is_block_start(i)):
                buf.append(lines[i].strip())
                i += 1
            out.append("<p>%s</p>" % inline(" ".join(buf), links))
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
{feed}</head>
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


def nav_html(current, root, pages=None):
    items = []
    for slug, label in (pages or PAGES):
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


def render(slug, src, meta, body, release, root="", pages=None, current=None):
    url = SITE_URL if slug == "index" else SITE_URL + slug + ".html"
    return strip_comments(LAYOUT.format(url=url, site_url=SITE_URL,
        title=html.escape(meta["title"] if slug == "index" else meta["title"] + " | ContainerSplice"),
        description=html.escape(meta["description"]), root=root, src=src, nav=nav_html(current or slug, root, pages),
        feed=('<link rel="alternate" type="application/rss+xml" title="ContainerSplice blog" href="%sfeed.xml">\n' % root)
        if pages and ("blog", "Blog") in pages else "",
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


BLOG_DIR = SITE / "blog"
FRONT_RE = re.compile(r"\A---\n(.*?)\n---\n", re.S)


def read_posts():
    """site/blog/*.md with front matter (title, description, date YYYY-MM-DD, status published|draft).
    Only published posts are built; newest first. The file name without .md is the slug (blog-<slug>.html)."""
    posts = []
    if not BLOG_DIR.is_dir():
        return posts
    for f in sorted(BLOG_DIR.glob("*.md")):
        raw = f.read_text(encoding="utf-8")
        m = FRONT_RE.match(raw)
        if not m:
            raise SystemExit("%s: needs a --- front matter block" % f)
        meta = dict(re.findall(r"^(\w+):\s*(.*?)\s*$", m.group(1), re.M))
        for k in ("title", "description", "date", "status"):
            if k not in meta:
                raise SystemExit("%s: front matter lacks %s" % (f, k))
        if not re.fullmatch(r"\d{4}-\d{2}-\d{2}", meta["date"]) or meta["status"] not in ("published", "draft"):
            raise SystemExit("%s: date must be YYYY-MM-DD and status published or draft" % f)
        if meta["status"] != "published":
            continue
        try:
            body = md_to_html(raw[m.end():], links=True)
        except MarkdownError as e:
            raise SystemExit("%s cannot be rendered: %s" % (f, e))
        if "</h1>" not in body:
            raise SystemExit("%s: a post needs one '# ' heading" % f)
        date = '<p class="meta">%s</p>' % html.escape(meta["date"])
        body = re.sub(r"(</h1>)", lambda x: x.group(1) + "\n" + date, body, count=1)
        posts.append(dict(meta, slug="blog-" + f.stem, body=body, src="blog/" + f.name))
    return sorted(posts, key=lambda p: p["date"], reverse=True)


def blog_index(posts):
    items = "".join('<li><a href="%s.html">%s</a> <span class="meta">%s</span><br>%s</li>' % (
        html.escape(p["slug"]), html.escape(p["title"]), html.escape(p["date"]), html.escape(p["description"])) for p in posts)
    return ("<h1>Blog</h1>\n<ul class=\"posts\">%s</ul>\n"
            '<p class="meta">Follow new posts with the <a href="feed.xml">RSS feed</a>.</p>' % items)


def feed_xml(posts):
    """RSS 2.0 feed of the published posts (newest first). Deterministic: dates come from the posts only."""
    import datetime
    from xml.sax.saxutils import escape

    def rfc822(d):
        t = datetime.date.fromisoformat(d)  # locale-independent names (strftime %a/%b follow the locale)
        return "%s, %02d %s %d 00:00:00 +0000" % ("Mon Tue Wed Thu Fri Sat Sun".split()[t.weekday()], t.day,
                                                 "Jan Feb Mar Apr May Jun Jul Aug Sep Oct Nov Dec".split()[t.month - 1], t.year)
    items = "".join(
        "<item><title>%s</title><link>%s</link><guid isPermaLink=\"true\">%s</guid><pubDate>%s</pubDate>"
        "<description>%s</description></item>\n" % (escape(p["title"]), SITE_URL + p["slug"] + ".html",
                                                     SITE_URL + p["slug"] + ".html", rfc822(p["date"]), escape(p["description"]))
        for p in posts)
    return ('<?xml version="1.0" encoding="utf-8"?>\n<rss version="2.0"><channel>\n'
            "<title>ContainerSplice blog</title><link>%sblog.html</link>\n"
            "<description>Articles about building container images with ContainerSplice.</description>\n"
            "<language>en</language><lastBuildDate>%s</lastBuildDate>\n%s</channel></rss>\n"
            % (SITE_URL, rfc822(posts[0]["date"]), items))


def build(out, release=False):
    out = Path(out)
    if out.exists():
        shutil.rmtree(out)
    out.mkdir(parents=True)
    written = []
    posts = read_posts()
    pages = PAGES + ([("blog", "Blog")] if posts else [])
    for p in posts:
        (out / (p["slug"] + ".html")).write_text(render(p["slug"], p["src"], p, p["body"], release, pages=pages,
                                                        current="blog"), encoding="utf-8")
        written.append(p["slug"] + ".html")
    if posts:
        meta = {"title": "Blog", "description": "Articles about building container images with ContainerSplice."}
        (out / "blog.html").write_text(render("blog", "(generated from site/blog/)", meta, blog_index(posts), release,
                                              pages=pages), encoding="utf-8")
        written.append("blog.html")
        (out / "feed.xml").write_text(feed_xml(posts), encoding="utf-8")
        written.append("feed.xml")
    for slug, _label in PAGES:
        if slug == "instructions":
            meta = {"title": "Supported instructions", "description":
                    "Which Dockerfile instructions ContainerSplice supports, plans, or rejects, generated from the language reference."}
            body, src = instructions_body(), "(generated from docs/language.md)"
        else:
            meta, body = read_fragment(SITE / "pages" / (slug + ".html"))
            src = slug + ".html"
        (out / (slug + ".html")).write_text(render(slug, src, meta, body, release, pages=pages), encoding="utf-8")
        written.append(slug + ".html")
    meta, body = read_fragment(SITE / "pages" / "404.html")
    (out / "404.html").write_text(render("404", "404.html", meta, body, release, root="/", pages=pages), encoding="utf-8")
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
