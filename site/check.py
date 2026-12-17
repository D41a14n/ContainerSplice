#!/usr/bin/env python3
"""Check the built ContainerSplice site (Python standard library only).

    python3 site/check.py [--dir DIR] [--strict]

Without --dir the site is built into a temporary directory first, so the check always runs against what build.py produces from the
current sources (including docs/language.md). Errors (exit 1):
  - any external URL or other external reference (http(s)://, //host, mailto:, url(...) in CSS), scripts, iframes, forms, meta refresh,
    event handlers, remote stylesheets or fonts
  - banned claim words (faster, fastest, quicker, "x times", benchmark, performance, speed, safer than, safe, secure, drop-in, ...)
  - broken internal links or missing #fragments; unbalanced tags; missing title, lang, viewport, h1 or legal footer
  - a CNAME file anywhere (nothing may be published by accident); unexpected file types or symlinks in the output
  - strings from tools/export-public/denylist.txt (when that private file exists in the checkout)
Measured claims (D-138): a blog post whose front matter has `evidence:` (space-separated repository paths, each of
which must exist) and `qa:` (the PR with qa's approval: "PR #123") may use speed, performance, benchmark and
multiplier wording; every other rule still applies to it. A post with only one of the two keys is an error. Evidence
paths must lie below bench/ or marketing/blog-evidence/. The checker cannot see whether the named PR really carries
"Review by qa: APPROVE"; reviewer and lead confirm that before merge. With --dir the front matter is read from the
current source tree, not from the tree the directory was built from.
Warnings (errors with --strict): internal references (team roles, private documents) and wording that needs the
claims-policy review (reproducible, guarantee, compromised, ...).
"""
import argparse
import re
import sys
import tempfile
from html.parser import HTMLParser
from pathlib import Path

SITE = Path(__file__).resolve().parent
ROOT = SITE.parent
sys.path.insert(0, str(SITE))

BANNED = [  # (regex, why)
    (r"\bfaster\b|\bfastest\b|\bquicker\b|\bquickest\b", "speed comparison"),
    (r"\bspeed(s|y|up|-up)?\b", "speed claim"),
    (r"\bperformance\b", "performance claim"),
    (r"\bbenchmarks?\b|\bbenchmarking\b", "benchmark"),
    (r"\b\d+(\.\d+)?\s*(x|×)\b(?!\w)|\bx times\b|\btimes (faster|quicker|smaller|safer)\b", "multiplier claim"),
    (r"\bsafer\b|\bsafest\b|\bsafer than\b", "safety comparison"),
    (r"\bsafe\b|\bsafely\b|\bsecure\b|\bsecurely\b|\bvulnerability-free\b|\bbulletproof\b", "safety wording (claims-policy rule 7)"),
    (r"\bdrop-in\b|(?<!\w)100\s?%", "compatibility wording (claims-policy rule 8)"),
    (r"\bblazing\b|\blightning\b|\bproduction-ready\b|\bbattle-tested\b|\benterprise-grade\b|\bbest-in-class\b", "marketing superlative"),
]
# BANNED entries a post with evidence and qa approval may use (D-138, claims-policy rules 1-4).
EVIDENCE_ROOTS = ("bench", "marketing/blog-evidence")
MEASURED_OK = {"speed comparison", "speed claim", "performance claim", "benchmark", "multiplier claim"}
REVIEW = [  # warnings: the claims-policy review must look at these
    (r"reproducib|byte-identical|\bsame inputs?\b|same image|\bguarantee", "reproducibility / guarantee wording (claims-policy rule 7)"),
    (r"\bcompromised\b|\bimmune\b|\bprotects?\b", "protection wording (claims-policy rule 7)"),
    (r"\bcompatib", "compatibility wording (claims-policy rule 8)"),
]
INTERNAL = [  # warnings: dangling references to private material
    # Decision numbers (D-nnn) and known-deviation IDs (KD-nnn) are kept in public text by the user's choice (2026-11-23).
    (r"\bdev-core\b|\bdev-cli\b|\bdevops\b", "internal role name"),
    (r"docs/(DECISIONS|STATUS|PLAN|COSTS|THREAT-MODEL|legal|research|web)", "private document reference"),
]
ALLOWED_SUFFIXES = {".html", ".css", ".txt", ".png", ".gif", ".xml"}
VOID = {"meta", "link", "br", "hr", "img", "input", "source", "area", "base", "col", "embed", "param", "track", "wbr"}
FORBIDDEN_TAGS = {"script", "iframe", "object", "embed", "form", "frame", "frameset", "applet", "base", "audio", "video", "source", "svg", "canvas"}
LEGAL_MUST_CONTAIN = [
    "Apache License 2.0",
    "Docker and the Docker logo are trademarks or registered trademarks of Docker, Inc.",
    "not affiliated with, sponsored by, or endorsed by Docker, Inc.",
]


class Page(HTMLParser):
    def __init__(self):
        super().__init__(convert_charrefs=True)
        self.stack, self.errors = [], []
        self.text, self.links, self.ids, self.attrs = [], [], set(), []
        self.title, self.in_title, self.h1 = "", False, 0
        self.has_viewport = self.has_charset = False
        self.lang = None
        self.in_footer = False
        self.footer = []
        self.doctype = False

    def handle_decl(self, decl):
        if decl.lower().startswith("doctype"):
            self.doctype = True

    def handle_starttag(self, tag, attrs):
        a = dict(attrs)
        self.attrs.append((tag, a))
        if tag in FORBIDDEN_TAGS:
            self.errors.append("forbidden tag <%s>" % tag)
        if tag not in VOID:
            self.stack.append(tag)
        if tag == "html":
            self.lang = a.get("lang")
        if tag == "title":
            self.in_title = True
        if tag == "footer":
            self.in_footer = True
        if tag == "h1":
            self.h1 += 1
        if tag == "meta":
            if a.get("name") == "viewport":
                self.has_viewport = True
            if "charset" in a:
                self.has_charset = True
            if (a.get("http-equiv") or "").lower() == "refresh":
                self.errors.append("meta refresh")
        if tag == "link" and (a.get("rel") or "").lower() != "stylesheet" and not (
                (a.get("rel") or "").lower() == "alternate" and a.get("type") == "application/rss+xml"):
            self.errors.append("<link rel=%s> is not allowed" % a.get("rel"))
        if "id" in a:
            self.ids.add(a["id"])
        for k in a:
            if k.startswith("on"):
                self.errors.append("event handler attribute %s" % k)
        for k in ("href", "src", "action", "poster", "srcset", "data", "cite", "formaction"):
            if k in a and a[k] is not None:
                if k == "srcset":
                    for candidate in a[k].split(","):
                        parts = candidate.strip().split()
                        if parts:
                            self.links.append((tag, k, parts[0]))
                else:
                    self.links.append((tag, k, a[k]))

    def handle_endtag(self, tag):
        if tag == "footer":
            self.in_footer = False
        if tag in VOID:
            return
        if not self.stack or self.stack[-1] != tag:
            self.errors.append("unbalanced </%s> (open: %s)" % (tag, self.stack[-1] if self.stack else "none"))
            if tag in self.stack:
                while self.stack and self.stack.pop() != tag:
                    pass
        else:
            self.stack.pop()
        if tag == "title":
            self.in_title = False

    def handle_data(self, data):
        if self.in_title:
            self.title += data
        self.text.append(data)
        if self.in_footer:
            self.footer.append(data)

    def close(self):
        super().close()
        if self.stack:
            self.errors.append("unclosed tags: %s" % ", ".join(self.stack))


def strip_query(u):
    return re.split(r"[?]", u, maxsplit=1)[0]


def measured_posts(errors):
    """{page name: True} for blog posts with valid `evidence:` and `qa:` front matter (D-138); problems go to errors."""
    import build
    ok = {}
    blog = Path(build.BLOG_DIR)
    if not blog.is_dir():
        return ok
    for f in sorted(blog.glob("*.md")):
        m = build.FRONT_RE.match(f.read_text(encoding="utf-8"))
        if not m:
            continue
        meta = dict(re.findall(r"^(\w+):\s*(.*?)\s*$", m.group(1), re.M))
        ev, qa = meta.get("evidence", ""), meta.get("qa", "")
        if not ev and not qa:
            continue
        name = "blog-%s.html" % f.stem
        if not ev or not qa:
            errors.append("%s: measured claims need both evidence: and qa: in the front matter" % name)
            continue
        if not re.fullmatch(r"PR #\d+", qa):
            errors.append("%s: qa: must name the PR with qa's approval, as \"PR #123\" (found %r)" % (name, qa))
            continue
        missing = [e for e in ev.split() if ".." in Path(e).parts or Path(e).is_absolute() or not (ROOT / e).exists()]
        if missing:
            errors.append("%s: evidence path(s) not in the repository: %s" % (name, " ".join(missing)))
            continue
        # Evidence lives below one of these roots and is more specific than the root itself (not ".", "site", "bench").
        loose = [e for e in ev.split()
                 if not any(Path(e).parts[:len(Path(r).parts)] == Path(r).parts and len(Path(e).parts) > len(Path(r).parts)
                            for r in EVIDENCE_ROOTS)]
        if loose:
            errors.append("%s: evidence must be a file or directory below %s: %s" % (name, " or ".join(EVIDENCE_ROOTS), " ".join(loose)))
            continue
        ok[name] = True
    return ok


def check_dir(out, strict=False):
    out = Path(out).resolve()
    errors, warnings = [], []
    pages = {}
    measured = measured_posts(errors)

    # files
    for p in sorted(out.rglob("*")):
        rel = p.relative_to(out).as_posix()
        if p.is_symlink():
            errors.append("%s: symlink" % rel)
        elif p.is_file():
            if p.name.upper() == "CNAME" or p.name == "CNAME":
                errors.append("%s: a CNAME file would publish a domain; enable the custom domain in the Pages settings instead" % rel)
            if p.suffix == ".png" and not p.read_bytes().startswith(b"\x89PNG\r\n\x1a\n"):
                errors.append("%s: invalid PNG signature" % rel)
            if p.suffix not in ALLOWED_SUFFIXES:
                errors.append("%s: unexpected file type" % rel)
    for p in SITE.rglob("*"):
        if p.is_file() and p.name == "CNAME" and "public" not in p.relative_to(SITE).parts:
            errors.append("site/%s: CNAME file in the sources" % p.relative_to(SITE).as_posix())

    # private deny list, if this checkout has it
    deny = []
    allow = {}  # label -> [regex]: a matched value that matches one of them in full is ignored (as in export.sh)
    dl = ROOT / "tools" / "export-public" / "denylist.txt"
    if dl.is_file():
        for line in dl.read_text().splitlines():
            parts = line.split(None, 2)
            if len(parts) == 3 and parts[0] in ("hard", "allow"):
                try:
                    rx = re.compile(parts[2])
                except re.error:
                    continue
                if parts[0] == "hard":
                    deny.append((rx, parts[1]))
                else:
                    allow.setdefault(parts[1], []).append(rx)

    htmls = sorted(out.glob("*.html"))
    if not htmls:
        errors.append("no HTML files in %s" % out)
    for f in htmls:
        name = f.name
        raw = f.read_text(encoding="utf-8")
        parser = Page()
        parser.feed(raw)
        parser.close()
        pages[name] = parser
        for e in parser.errors:
            errors.append("%s: %s" % (name, e))
        if "TODO" in raw:
            errors.append("%s: contains TODO" % name)
        if "<!--" in raw:
            errors.append("%s: contains an HTML comment (build.py strips them)" % name)
        if not parser.doctype:
            errors.append("%s: missing doctype" % name)
        if not parser.lang:
            errors.append("%s: <html> has no lang" % name)
        if not parser.title.strip():
            errors.append("%s: empty <title>" % name)
        if not parser.has_viewport:
            errors.append("%s: no viewport meta" % name)
        if not parser.has_charset:
            errors.append("%s: no charset meta" % name)
        if parser.h1 != 1:
            errors.append("%s: expected exactly one <h1>, found %d" % (name, parser.h1))
        footer = " ".join(" ".join(parser.footer).split())
        for need in LEGAL_MUST_CONTAIN:
            if need not in footer:
                errors.append("%s: legal footer lacks: %s" % (name, need))
        # external references
        # Text may name the project's own hosts (install commands, identifiers); links (attributes) still may not.
        # Only host + (path, whitespace, markup or end): "containersplice.org@evil", ":443@evil" and lookalikes stay errors.
        own = re.sub(r"https://([a-z0-9-]+\.)*containersplice\.org(?=[/\s<\"'`)]|$)", "", raw)
        own = re.sub(r"https://github\.com/D41a14n/ContainerSplice(?=[/\s<\"'`)]|$)", "", own)
        if re.search(r"https?://|(?<![:\w])//[A-Za-z0-9.-]+\.[A-Za-z]{2,}", own):
            errors.append("%s: contains an external URL" % name)
        for tag, k, v in parser.links:
            v = v.strip()
            # The one external link allowed: the public source repository (an <a href>, never a resource).
            # No "." or ".." segment: a browser would resolve /ContainerSplice/../<other> to another repository.
            if (tag == "a" and k == "href"
                    and re.fullmatch(r"https://github\.com/D41a14n/ContainerSplice(/[A-Za-z0-9._-]+)*/?", v)
                    and not re.search(r"/\.\.?(/|$)", v)):
                continue
            if re.match(r"^[A-Za-z][A-Za-z0-9+.-]*:", v) or v.startswith("//"):
                errors.append("%s: external or non-local reference %s=%r" % (name, k, v))
        # visible text rules (title and description included)
        # User-selected navigation label (D-061), not a measured timing claim.
        # Exempt only this exact UI span; prose and metadata remain checked.
        claim_raw = raw.replace('<span class="explore-label" aria-hidden="true">Speed</span>', '')
        if name == "blog.html":  # a measured post's own index entry (title, date, description) shares its exemption
            for post in measured:
                claim_raw = re.sub(r'<li><a href="%s">.*?</li>' % re.escape(post), "", claim_raw, flags=re.S)
        claim_parser = Page()
        claim_parser.feed(claim_raw)
        claim_parser.close()
        visible = " ".join(claim_parser.text)
        for tag, a in parser.attrs:
            if tag == "meta" and a.get("name") == "description":
                visible += " " + (a.get("content") or "")
        for rx, why in BANNED:
            if measured.get(name) and why in MEASURED_OK:
                continue
            for m in re.finditer(rx, visible, re.I):
                errors.append("%s: banned wording %r (%s)" % (name, m.group(0), why))
        for rx, why in REVIEW + INTERNAL:
            hits = re.findall(rx, visible, re.I) if rx else []
            if hits:
                (errors if strict else warnings).append("%s: %d x %s" % (name, len(hits), why))
        for rx, label in deny:
            if any(not any(a.fullmatch(m.group(0)) for a in allow.get(label, [])) for m in rx.finditer(raw)):
                errors.append("%s: matches private deny rule %s" % (name, label))

    # feed: well-formed XML, only absolute links to this site, no markup that could run
    for f in sorted(out.glob("*.xml")):
        text = f.read_text(encoding="utf-8")
        try:
            import xml.etree.ElementTree as ET
            ET.fromstring(text)
        except Exception as e:  # noqa: BLE001
            errors.append("%s: not well-formed XML (%s)" % (f.name, e))
        if re.search(r"<!DOCTYPE|<!ENTITY|<script", text, re.I):
            errors.append("%s: DOCTYPE, ENTITY or script" % f.name)
        for u in re.findall(r"https?://[^\s<\"']+", text):
            if not u.startswith("https://beta.containersplice.org/"):
                errors.append("%s: link to another site: %s" % (f.name, u))

    # CSS
    css = out / "style.css"
    if css.is_file():
        text = css.read_text(encoding="utf-8")
        if re.search(r"@import|https?:|//[A-Za-z0-9.-]+\.[a-z]{2}|url\(\s*['\"]?(?!data:)", text):
            errors.append("style.css: @import, url(...) or an external reference")
    else:
        errors.append("style.css missing")

    # internal links and fragments
    for name, page in pages.items():
        for tag, k, v in page.links:
            v = v.strip()
            if re.match(r"^[A-Za-z][A-Za-z0-9+.-]*:", v) or v.startswith("//"):
                continue  # already reported
            target, _, frag = strip_query(v).partition("#")
            if target == "":
                dest, dname = page, name
            else:
                t = target.lstrip("/") if target.startswith("/") else (Path(name).parent / target).as_posix()
                if t.endswith("/") or t == "":
                    t += "index.html"
                path = (out / t).resolve()
                if out not in path.parents and path != out:
                    errors.append("%s: link escapes the site: %s" % (name, v))
                    continue
                if not path.is_file():
                    errors.append("%s: broken link %s=%r" % (name, k, v))
                    continue
                dname = path.name
                dest = pages.get(dname)
            if frag and dest is not None and frag not in dest.ids:
                errors.append("%s: link to missing fragment #%s in %s" % (name, frag, dname))
            if frag and dest is None and target.endswith((".css", ".txt")):
                errors.append("%s: fragment link into a non-HTML file: %r" % (name, v))

    return errors, warnings, len(pages)


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.split("\n")[0])
    ap.add_argument("--dir", help="check an already built directory instead of building one")
    ap.add_argument("--strict", action="store_true", help="treat warnings (internal references, claims-review wording) as errors")
    args = ap.parse_args(argv)
    if args.dir:
        errors, warnings, n = check_dir(args.dir, args.strict)
    else:
        import build
        with tempfile.TemporaryDirectory(prefix="site-check-") as tmp:
            build.build(Path(tmp) / "public", release=False)
            errors, warnings, n = check_dir(Path(tmp) / "public", args.strict)
    for w in warnings:
        print("WARN  " + w)
    for e in errors:
        print("ERROR " + e)
    print("check: %d pages, %d error(s), %d warning(s)%s" % (n, len(errors), len(warnings), " (strict)" if args.strict else ""))
    return 1 if errors else 0


if __name__ == "__main__":
    sys.exit(main())
