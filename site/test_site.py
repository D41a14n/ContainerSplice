"""Tests for site/build.py and site/check.py.   python3 -m unittest discover -s site -p 'test_*.py'"""
import os
import shutil
import sys
import tempfile
import unittest
from pathlib import Path

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))
import build  # noqa: E402
import check  # noqa: E402


class Tmp(unittest.TestCase):
    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp(prefix="sitetest-"))
        self.addCleanup(shutil.rmtree, self.tmp, True)

    def built(self, release=False):
        out = self.tmp / "public"
        build.build(out, release=release)
        return out

    def errors(self, out, strict=False):
        e, w, _ = check.check_dir(out, strict)
        return e, w


class BuildTests(Tmp):
    def test_site_builds_and_checks_clean(self):
        out = self.built()
        errors, _ = self.errors(out)
        self.assertEqual(errors, [])
        for name in ("index", "instructions", "never", "safety", "install", "404"):
            self.assertTrue((out / (name + ".html")).is_file(), name)

    def test_marketing_artwork_preserves_original_bytes(self):
        out = self.built()
        for name, source in build.MARKETING_ASSETS.items():
            self.assertEqual((out / name).read_bytes(), source.read_bytes())
        home = (out / "index.html").read_text(encoding="utf-8")
        for name in build.MARKETING_ASSETS:
            self.assertIn(name, home)

    def test_invalid_png_is_rejected(self):
        out = self.built()
        (out / "not-an-image.png").write_text("not PNG data")
        self.assertTrue(any("invalid PNG signature" in e for e in self.errors(out)[0]))

    def test_build_is_deterministic(self):
        a, b = self.tmp / "a", self.tmp / "b"
        build.build(a)
        build.build(b)
        for f in a.iterdir():
            self.assertEqual(f.read_bytes(), (b / f.name).read_bytes(), f.name)

    def test_draft_banner_unless_release(self):
        self.assertIn('class="draft"', (self.built() / "index.html").read_text())
        self.assertNotIn('class="draft"', (self.built(release=True) / "index.html").read_text())

    def test_no_cname_anywhere_in_the_sources(self):
        names = [p.name for p in HERE.rglob("*") if p.is_file()]
        self.assertNotIn("CNAME", names)

    def test_instruction_page_follows_the_language_reference(self):
        lang = self.tmp / "language.md"
        lang.write_text("# Lang\n\nintro\n\n## Statement table\n\n| A | B |\n|---|---|\n| `NEWINSTR` | Supported v9 |\n")
        old = build.LANGUAGE_MD
        build.LANGUAGE_MD = lang
        try:
            out = self.built()
        finally:
            build.LANGUAGE_MD = old
        text = (out / "instructions.html").read_text()
        self.assertIn("<code>NEWINSTR</code>", text)
        self.assertIn("Supported v9", text)
        real = (self.tmp / "real")
        build.build(real)
        self.assertNotIn("NEWINSTR", (real / "instructions.html").read_text())

    def test_real_language_table_rows_are_all_rendered(self):
        text = (build.LANGUAGE_MD).read_text()
        rows = [l for l in text.splitlines() if l.startswith("| ") and not l.startswith("| ---") and not l.startswith("|---")]
        html = (self.built() / "instructions.html").read_text()
        self.assertEqual(html.count("<tr>") - html.count("<thead><tr>"), len(rows) - html.count("<thead>"))


class MarkdownTests(unittest.TestCase):
    def test_escaping_and_code(self):
        h = build.md_to_html("Use `COPY <<EOF /x` and <b>raw</b> & more.")
        self.assertIn("<code>COPY &lt;&lt;EOF /x</code>", h)
        self.assertIn("&lt;b&gt;raw&lt;/b&gt; &amp; more", h)

    def test_table_with_pipe_inside_code(self):
        h = build.md_to_html("| a | b |\n|---|---|\n| `x|y` | **z** |\n")
        self.assertIn("<td><code>x|y</code></td><td><strong>z</strong></td>", h)

    def test_table_row_width_mismatch_is_an_error(self):
        with self.assertRaises(build.MarkdownError):
            build.md_to_html("| a | b |\n|---|---|\n| only one |\n")

    def test_fence_lists_and_continuations(self):
        h = build.md_to_html("```\nFROM x\n<RUN>\n```\n\n- one\n  more\n- two\n\n1. first\n2. second\n")
        self.assertIn("<pre><code>FROM x\n&lt;RUN&gt;</code></pre>", h)
        self.assertIn("<li>one more</li><li>two</li>", h)
        self.assertIn("<ol><li>first</li><li>second</li></ol>", h)

    def test_unterminated_fence_and_nested_list_fail_loudly(self):
        with self.assertRaises(build.MarkdownError):
            build.md_to_html("```\nnever closed\n")
        with self.assertRaises(build.MarkdownError):
            build.md_to_html("- a\n  - nested\n")

    def test_heading_ids_are_unique(self):
        h = build.md_to_html("## Same\n\n## Same\n")
        self.assertIn('id="same"', h)
        self.assertIn('id="same-2"', h)


class CheckTests(Tmp):
    def mutate(self, name, fn):
        out = self.built()
        p = out / name
        p.write_text(fn(p.read_text()))
        return out

    def assertFlags(self, out, needle, strict=False):
        errors, warnings = self.errors(out, strict)
        joined = "\n".join(errors + (warnings if not strict else []))
        self.assertIn(needle, joined)
        return errors, warnings

    def test_external_urls_and_references(self):
        cases = {
            "https link": lambda t: t.replace("<main", '<a href="https://example.org/">x</a><main', 1),
            "plain http text": lambda t: t.replace("<main", "<p>http://example.org</p><main", 1),
            "protocol-relative src": lambda t: t.replace("<main", '<img src="//cdn.example.org/a.png"><main', 1),
            "mailto": lambda t: t.replace("<main", '<a href="mailto:someone">m</a><main', 1),
            "remote stylesheet": lambda t: t.replace('href="style.css"', 'href="https://example.org/s.css"'),
            "other GitHub repository as a link": lambda t: t.replace("<main", '<a href="https://github.com/D41a14n/ContainerSplice' + '-Private">x</a><main', 1),
            "dot-dot path to another repository": lambda t: t.replace("<main", '<a href="https://github.com/D41a14n/ContainerSplice/../ContainerSplice' + '-Private">x</a><main', 1),
            "public repo as an image": lambda t: t.replace("<main", '<img src="https://github.com/D41a14n/ContainerSplice/x.png" alt=""><main', 1),
            "own host as a link": lambda t: t.replace("<main", '<a href="https://get.beta.containersplice.org/">x</a><main', 1),
            "private repository": lambda t: t.replace("<main", "<p>https://github.com/D41a14n/ContainerSplice" + "-Private</p><main", 1),
            "userinfo trick": lambda t: t.replace("<main", "<p>https://containersplice.org" + "@" + "evil.example/x</p><main", 1),
            "port and userinfo": lambda t: t.replace("<main", "<p>https://get.beta.containersplice.org:443" + "@" + "evil.example</p><main", 1),
            "lookalike host": lambda t: t.replace("<main", "<p>https://get.containersplice.org.evil.example/</p><main", 1),
        }
        for label, fn in cases.items():
            with self.subTest(label):
                out = self.mutate("index.html", fn)
                errors, _ = self.errors(out)
                self.assertTrue(errors, label)
                shutil.rmtree(out)

    def test_own_host_in_text_is_allowed(self):
        out = self.mutate("index.html", lambda t: t.replace("<main", "<pre><code>curl -fsSL https://get.beta.containersplice.org/ctrsp-setup</code></pre><main", 1))
        errors, _ = self.errors(out)
        self.assertFalse([e for e in errors if "external" in e], errors)
        shutil.rmtree(out)

    def test_banned_words(self):
        for word in ("faster", "fastest", "quicker", "3x", "4 x", "x times", "times faster", "benchmark", "benchmarks", "performance", "speed",
                     "safer than", "safe", "secure", "drop-in", "100%", "blazing", "production-ready"):
            with self.subTest(word):
                out = self.mutate("index.html", lambda t, w=word: t.replace("<main id=\"main\">", '<main id="main"><p>It is %s.</p>' % w, 1))
                errors, _ = self.errors(out)
                self.assertTrue(any("banned wording" in e for e in errors), word)
                shutil.rmtree(out)

    def test_todo_fails(self):
        out = self.mutate("index.html", lambda t: t.replace("<main id=\"main\">", '<main id="main"><p>TODO fix</p>', 1))
        errors, _ = self.errors(out)
        self.assertTrue(any("contains TODO" in e for e in errors), errors)
        shutil.rmtree(out)

    def test_comments_are_stripped(self):
        page = build.render("x", "x.html", {"title": "T", "description": "D"},
                            "<!-- draft: TODO ask legal -->\n<h1>T</h1>\n<pre><code>&lt;!-- kept --&gt;</code></pre>", False)
        self.assertNotIn("<!--", page)
        self.assertNotIn("ask legal", page)
        self.assertIn("&lt;!-- kept --&gt;", page)
        out = self.built()
        for f in Path(out).glob("*.html"):
            self.assertNotIn("<!--", f.read_text(encoding="utf-8"), f.name)
        shutil.rmtree(out)

    def test_banned_words_in_title_and_description_are_found(self):
        out = self.mutate("index.html", lambda t: t.replace('<meta name="description" content="', '<meta name="description" content="Much faster. ', 1))
        self.assertFlags(out, "banned wording 'faster'")

    def test_words_that_look_similar_are_not_flagged(self):
        out = self.mutate("index.html", lambda t: t.replace("<main id=\"main\">", '<main id="main"><p>safety, security, fastened, 0755, 3.20</p>', 1))
        errors, _ = self.errors(out)
        self.assertEqual(errors, [])

    def test_broken_links_and_fragments(self):
        out = self.mutate("index.html", lambda t: t.replace("<main", '<a href="missing.html">a</a><a href="never.html#nope">b</a><a href="#nope">c</a><main', 1))
        errors, _ = self.errors(out)
        joined = "\n".join(errors)
        self.assertIn("broken link", joined)
        self.assertIn("missing fragment #nope in never.html", joined)
        self.assertIn("missing fragment #nope in index.html", joined)

    def test_valid_fragment_link_passes(self):
        out = self.mutate("index.html", lambda t: t.replace("<main", '<a href="instructions.html#statement-table">ok</a><main', 1))
        self.assertEqual(self.errors(out)[0], [])

    def test_forbidden_tags_and_handlers(self):
        for snippet in ('<script>1</script>', '<iframe></iframe>', '<form></form>', '<p onclick="x()">a</p>',
                        '<meta http-equiv="refresh" content="0">'):
            with self.subTest(snippet):
                out = self.mutate("index.html", lambda t, s=snippet: t.replace("<main", s + "<main", 1))
                self.assertTrue(self.errors(out)[0], snippet)
                shutil.rmtree(out)

    def test_structure_errors(self):
        out = self.mutate("never.html", lambda t: t.replace("</ul>", "", 1))
        self.assertFlags(out, "never.html: unbalanced")
        out = self.mutate("safety.html", lambda t: t.replace("not affiliated with, sponsored by, or endorsed by Docker, Inc.", ""))
        self.assertFlags(out, "legal footer lacks")
        out = self.mutate("install.html", lambda t: t.replace("<h1>", "<h2>").replace("</h1>", "</h2>", 1))
        self.assertFlags(out, "exactly one <h1>")

    def test_cname_symlink_and_odd_files(self):
        out = self.built()
        (out / "CNAME").write_text("containersplice.org\n")
        self.assertFlags(out, "CNAME")
        out = self.built()
        os.symlink("index.html", out / "link.html")
        self.assertFlags(out, "symlink")
        out = self.built()
        (out / "app.js").write_text("1\n")
        self.assertFlags(out, "unexpected file type")

    def test_css_external_reference(self):
        out = self.built()
        (out / "style.css").write_text('@import url("https://fonts.example/x.css");\nbody { color: red; }\n')
        self.assertFlags(out, "style.css")

    def test_strict_turns_internal_references_into_errors(self):
        out = self.mutate("index.html", lambda t: t.replace("<main", "<p>see docs/DECISIONS.md, ask devops</p><main", 1))
        errors, warnings = self.errors(out)
        self.assertEqual(errors, [])
        self.assertTrue(any("private document reference" in w for w in warnings))
        errors, _ = self.errors(out, strict=True)
        self.assertTrue(any("internal role name" in e for e in errors))
        shutil.rmtree(out)

    def test_decision_numbers_are_allowed(self):
        out = self.mutate("index.html", lambda t: t.replace("<main", "<p>Supported since D-051, known deviation KD-009, D-115.</p><main", 1))
        errors, _ = self.errors(out, strict=True)
        self.assertEqual(errors, [])
        shutil.rmtree(out)

    def test_command_line_exit_codes(self):
        out = self.built()
        self.assertEqual(check.main(["--dir", str(out)]), 0)
        (out / "CNAME").write_text("x\n")
        self.assertEqual(check.main(["--dir", str(out)]), 1)
        self.assertEqual(check.main([]), 0)  # builds from the sources and checks


class BlogTests(unittest.TestCase):
    def setUp(self):
        self.dir = Path(tempfile.mkdtemp())
        self.saved = build.BLOG_DIR
        build.BLOG_DIR = self.dir

    def tearDown(self):
        build.BLOG_DIR = self.saved
        shutil.rmtree(self.dir)

    def post(self, name, status="published", date="2026-12-08", body="# T\n\nSee [verify](verify.html).\n"):
        (self.dir / name).write_text("---\ntitle: T %s\ndescription: D\ndate: %s\nstatus: %s\n---\n\n%s" % (
            name, date, status, body), encoding="utf-8")

    def test_published_posts_are_built_newest_first_and_drafts_skipped(self):
        self.post("a.md", date="2026-01-01")
        self.post("b.md", date="2026-02-01")
        self.post("c.md", status="draft")
        posts = build.read_posts()
        self.assertEqual([p["slug"] for p in posts], ["blog-b", "blog-a"])

    def test_links_and_images_only_in_posts(self):
        self.assertEqual(build.inline("[x](y.html)"), "[x](y.html)")
        self.assertEqual(build.inline("[x](y.html) ![a](b.gif)", links=True),
                         '<a href="y.html">x</a> <img src="b.gif" alt="a" loading="lazy">')
        self.assertEqual(build.inline("`[x](y)`", links=True), "<code>[x](y)</code>")

    def test_no_posts_no_blog_page_or_nav(self):
        out = Path(tempfile.mkdtemp())
        try:
            build.build(out)
            self.assertFalse((out / "blog.html").exists())
            self.assertNotIn('href="blog.html"', (out / "index.html").read_text(encoding="utf-8"))
        finally:
            shutil.rmtree(out)

    def test_blog_builds_and_checks_clean(self):
        self.post("hello.md")
        out = Path(tempfile.mkdtemp())
        try:
            build.build(out)
            self.assertIn('href="blog.html"', (out / "index.html").read_text(encoding="utf-8"))
            self.assertIn('<a href="verify.html">verify</a>', (out / "blog-hello.html").read_text(encoding="utf-8"))
            errors, _, _ = check.check_dir(out)
            self.assertEqual(errors, [])
        finally:
            shutil.rmtree(out)

    def _measured(self, front):
        body = "# T\n\nctrsp was 5.9x faster in our benchmark: a speed and performance note.\n"
        (self.dir / "m.md").write_text("---\ntitle: T faster\ndescription: D faster\ndate: 2026-12-17\nstatus: published\n%s---\n\n%s"
                                       % (front, body), encoding="utf-8")
        out = Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, out, True)
        build.build(out)
        return check.check_dir(out)[0]

    def test_speed_wording_needs_evidence_and_qa(self):
        errors = self._measured("")
        self.assertTrue(any("banned wording" in e and "blog-m.html" in e for e in errors))
        self.assertEqual(self._measured("evidence: bench/README.md\nqa: PR #1\n"), [])
        # the index entry of a measured post may carry the wording; another post's entry still may not
        self.post("other.md", body="# T\n\nPlain.\n")
        (self.dir / "other.md").write_text((self.dir / "other.md").read_text().replace("description: D", "description: faster"))
        errors = self._measured("evidence: bench/README.md\nqa: PR #1\n")
        self.assertTrue(any(e.startswith("blog.html") and "faster" in e for e in errors), errors)
        (self.dir / "other.md").unlink()
        self.assertTrue(any("both evidence: and qa:" in e for e in self._measured("evidence: bench/README.md\n")))
        self.assertTrue(any("not in the repository" in e for e in self._measured("evidence: no/such/dir\nqa: PR #1\n")))
        self.assertTrue(any("not in the repository" in e for e in self._measured("evidence: ../etc\nqa: PR #1\n")))
        self.assertTrue(any("must name the PR" in e for e in self._measured("evidence: bench/README.md\nqa: pending\n")))
        for loose in (".", "site", "bench", "site/check.py"):
            self.assertTrue(any("evidence must be" in e for e in self._measured("evidence: %s\nqa: PR #1\n" % loose)), loose)
        for bad in ("#1", "PR #9 comment 3", "PR 9"):
            self.assertTrue(any("must name the PR" in e for e in self._measured("evidence: bench/README.md\nqa: %s\n" % bad)), bad)

    def test_measured_post_keeps_the_other_rules(self):
        (self.dir / "m.md").write_text("---\ntitle: T\ndescription: D\ndate: 2026-12-17\nstatus: published\n"
                                       "evidence: bench/README.md\nqa: PR #1\n---\n\n# T\n\nIt is safe and a drop-in.\n",
                                       encoding="utf-8")
        out = Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, out, True)
        build.build(out)
        errors = check.check_dir(out)[0]
        self.assertTrue(any("'safe'" in e for e in errors))
        self.assertTrue(any("drop-in" in e for e in errors))

    def test_link_target_with_parentheses(self):
        self.assertEqual(build.inline("[x](a(b).html)", links=True), '<a href="a(b).html">x</a>')

    def test_post_without_heading_fails(self):
        self.post("x.md", body="no heading\n")
        with self.assertRaises(SystemExit):
            build.read_posts()

    def test_feed_lists_posts_and_checks_clean(self):
        self.post("a.md", date="2026-01-05")
        self.post("b.md", date="2026-02-01")
        out = Path(tempfile.mkdtemp())
        try:
            build.build(out)
            feed = (out / "feed.xml").read_text(encoding="utf-8")
            self.assertLess(feed.index("blog-b.html"), feed.index("blog-a.html"))
            self.assertIn("<pubDate>Mon, 05 Jan 2026 00:00:00 +0000</pubDate>", feed)
            self.assertIn('type="application/rss+xml"', (out / "index.html").read_text(encoding="utf-8"))
            errors, _, _ = check.check_dir(out)
            self.assertEqual(errors, [])
            (out / "feed.xml").write_text(feed.replace("</channel>", "<link>https://evil.example/</link></channel>"), encoding="utf-8")
            errors, _, _ = check.check_dir(out)
            self.assertTrue(any("another site" in e for e in errors))
        finally:
            shutil.rmtree(out)

    def test_no_feed_without_posts(self):
        out = Path(tempfile.mkdtemp())
        try:
            build.build(out)
            self.assertFalse((out / "feed.xml").exists())
            self.assertNotIn("rss+xml", (out / "index.html").read_text(encoding="utf-8"))
        finally:
            shutil.rmtree(out)

    def test_missing_front_matter_fails(self):
        (self.dir / "x.md").write_text("# no front matter\n", encoding="utf-8")
        with self.assertRaises(SystemExit):
            build.read_posts()


if __name__ == "__main__":
    unittest.main()
