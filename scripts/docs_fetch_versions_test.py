# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: Apache-2.0

import contextlib
import importlib.util
import io
import re
import subprocess
import tarfile
import tempfile
import unittest
from pathlib import Path
from unittest import mock


SCRIPT_PATH = Path(__file__).with_name("docs-fetch-versions.py")
SPEC = importlib.util.spec_from_file_location("docs_fetch_versions", SCRIPT_PATH)
assert SPEC is not None
assert SPEC.loader is not None
docs_fetch_versions = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(docs_fetch_versions)


class FetchVersionTest(unittest.TestCase):
    def test_stages_release_page_and_adds_it_to_navigation(self) -> None:
        archive = io.BytesIO()
        with tarfile.open(fileobj=archive, mode="w"):
            pass

        root_pages = {
            "README.md": "# Overview\n",
            "RELEASE.md": "# Release Process\n",
            "CONTRIBUTING.md": (
                "# Contributing\n\n"
                "Follow the [release process](RELEASE.md) when publishing.\n"
            ),
        }
        git_archive = subprocess.CompletedProcess(
            args=["git", "archive"],
            returncode=0,
            stdout=archive.getvalue(),
        )

        with tempfile.TemporaryDirectory() as temp_dir:
            with (
                mock.patch.object(docs_fetch_versions, "VERSIONS_DIR", Path(temp_dir)),
                mock.patch.object(
                    docs_fetch_versions,
                    "get_git_file",
                    side_effect=lambda _tag, path: root_pages.get(path),
                ),
                mock.patch.object(docs_fetch_versions.subprocess, "run", return_value=git_archive),
            ):
                files = docs_fetch_versions.fetch_version("1.2", "v1.2.3")

            release_page = Path(temp_dir, "1.2-content", "release.md")
            self.assertEqual(
                release_page.read_text(encoding="utf-8"),
                "# Release Process\n",
            )
            self.assertEqual(
                files,
                ["overview.md", "release.md", "contributing.md"],
            )

            contributing_page = Path(temp_dir, "1.2-content", "contributing.md")
            contributing_content = contributing_page.read_text(encoding="utf-8")
            self.assertIn("[release process](release.md)", contributing_content)
            self.assertNotIn("[release process](RELEASE.md)", contributing_content)

            navigation = docs_fetch_versions.generate_nav_yml("1.2", files)
            self.assertIn("  - page: Release Process\n", navigation)
            self.assertIn("    path: 1.2-content/release.md\n", navigation)
            self.assertIn("    slug: release\n", navigation)


BLOB = "https://github.com/dsx-ai-factory/fleet-intelligence-agent/blob/v1.2.3"
RAW = "https://github.com/dsx-ai-factory/fleet-intelligence-agent/raw/v1.2.3"
STAGED_PAGES = {
    "README.md": "overview.md",
    "RELEASE.md": "release.md",
    "CONTRIBUTING.md": "contributing.md",
    "docs/install-deb.md": "install-deb.md",
    "docs/configuration.md": "configuration.md",
    "docs/usage.md": "usage.md",
}


def fix(content: str, source_path: str) -> str:
    return docs_fetch_versions.fix_mdx(content, source_path, STAGED_PAGES, "v1.2.3")


class LinkRewriteTest(unittest.TestCase):
    def setUp(self) -> None:
        # Every repo path exists at the fake tag except ones named missing*.
        patcher = mock.patch.object(
            docs_fetch_versions,
            "git_path_exists",
            side_effect=lambda _tag, path: not Path(path).name.startswith("missing"),
        )
        patcher.start()
        self.addCleanup(patcher.stop)

    def test_rewrites_relative_links_for_flattened_layout(self) -> None:
        cases = [
            # (source file, link target, expected target)
            ("README.md", "docs/install-deb.md", "install-deb.md"),
            ("README.md", "./docs/configuration.md#slurm", "configuration.md#slurm"),
            ("README.md", "CODE_OF_CONDUCT.md", f"{BLOB}/CODE_OF_CONDUCT.md"),
            ("CONTRIBUTING.md", "RELEASE.md", "release.md"),
            ("docs/usage.md", "configuration.md#where", "configuration.md#where"),
            ("docs/usage.md", "../README.md#supported-platforms", "overview.md#supported-platforms"),
            ("docs/usage.md", "../CONTRIBUTING.md", "contributing.md"),
            ("docs/usage.md", "missing.md", f"{BLOB}/docs/missing.md"),
            (
                "docs/usage.md",
                "../deployments/helm/chart/README.md#labels",
                f"{BLOB}/deployments/helm/chart/README.md#labels",
            ),
        ]
        for source, target, expected in cases:
            with self.subTest(source=source, target=target):
                self.assertEqual(fix(f"See [x]({target}).", source), f"See [x]({expected}).")

    def test_reports_links_to_paths_missing_at_tag(self) -> None:
        stderr = io.StringIO()
        with contextlib.redirect_stderr(stderr):
            fix("[x](missing.md) [y](configuration.md) [z](../CODE_OF_CONDUCT.md)", "docs/usage.md")
        self.assertIn("missing.md", stderr.getvalue())
        self.assertNotIn("configuration.md", stderr.getvalue())
        self.assertNotIn("CODE_OF_CONDUCT.md", stderr.getvalue())

    def test_leaves_non_relative_targets_unchanged(self) -> None:
        for target in [
            "https://example.com/a.md",
            "mailto:someone@example.com",
            "#local-anchor",
            "/fleet-intel/agent/usage",
        ]:
            with self.subTest(target=target):
                self.assertEqual(fix(f"[x]({target})", "README.md"), f"[x]({target})")

    def test_converts_bare_autolinks_only(self) -> None:
        cases = [
            ("See <https://example.com/a>.", "See [https://example.com/a](https://example.com/a)."),
            ("Use `<https://example.com/a>` here.", "Use `<https://example.com/a>` here."),
            ("[x](<https://example.com/a>)", "[x](<https://example.com/a>)"),
            ("[u]: <https://example.com/a>", "[u]: <https://example.com/a>"),
            ("[x]( <https://example.com/a> )", "[x]( <https://example.com/a> )"),
        ]
        for content, expected in cases:
            with self.subTest(content=content):
                self.assertEqual(fix(content, "README.md"), expected)

    def test_leaves_code_unchanged(self) -> None:
        cases = {
            "inline code": "Use `[x](docs/usage.md)` here.",
            "double-backtick inline code": "Use ``[x](docs/usage.md)`` or `` `[x](docs/usage.md)` ``.",
            "backtick fence": "```\n[x](docs/usage.md)\n```\n",
            "tilde fence": "~~~md\n[x](docs/usage.md)\n~~~\n",
            "shorter run inside longer fence": "````\n```\n[x](docs/usage.md)\n```\n````\n",
            "closing marker with info string": "```\n```md\n[x](docs/usage.md)\n```\n",
            "other marker inside fence": "~~~\n```\n[x](docs/usage.md)\n~~~\n",
        }
        for name, content in cases.items():
            with self.subTest(name):
                self.assertEqual(fix(content, "README.md"), content)

    def test_rewrites_links_after_code(self) -> None:
        cases = [
            ("``a`b`` [x](docs/usage.md)", "``a`b`` [x](usage.md)"),
            ("~~~\ncode\n~~~\n[x](docs/usage.md)", "~~~\ncode\n~~~\n[x](usage.md)"),
            ("````\n```\n````\n[x](docs/usage.md)", "````\n```\n````\n[x](usage.md)"),
            ("```x``` [x](docs/usage.md)", "```x``` [x](usage.md)"),
        ]
        for content, expected in cases:
            with self.subTest(content=content):
                self.assertEqual(fix(content, "README.md"), expected)

    def test_preserves_link_text_and_title(self) -> None:
        self.assertEqual(
            fix('[`a[0]` docs](docs/usage.md "Usage")', "README.md"),
            '[`a[0]` docs](usage.md "Usage")',
        )

    def test_rewrites_links_with_any_title_form(self) -> None:
        for title in ['"Usage"', "'Usage'", "(Usage)"]:
            with self.subTest(title=title):
                self.assertEqual(fix(f"[x](docs/usage.md {title})", "README.md"), f"[x](usage.md {title})")

    def test_points_relative_images_at_raw_files(self) -> None:
        self.assertEqual(
            fix("![diagram](images/flow.png)", "docs/usage.md"),
            f"![diagram]({RAW}/docs/images/flow.png)",
        )

    def test_respects_escaped_link_syntax(self) -> None:
        cases = [
            ("\\![x](docs/usage.md)", "\\![x](usage.md)"),
            ("\\[x](docs/usage.md)", "\\[x](docs/usage.md)"),
            ("\\\\[x](docs/usage.md)", "\\\\[x](usage.md)"),
            ("\\\\![d](docs/flow.png)", f"\\\\![d]({RAW}/docs/flow.png)"),
        ]
        for content, expected in cases:
            with self.subTest(content=content):
                self.assertEqual(fix(content, "README.md"), expected)

    def test_keeps_balanced_parentheses_in_targets(self) -> None:
        cases = [
            ("[x](docs/flow(v2).md)", f"[x]({BLOB}/docs/flow(v2).md)", "docs/flow(v2).md"),
            ("![d](docs/flow(v2).png)", f"![d]({RAW}/docs/flow(v2).png)", "docs/flow(v2).png"),
            ("![d][v2]\n\n[v2]: images/f(v2).png", f"![d]({RAW}/images/f(v2).png)\n\n[v2]: {BLOB}/images/f(v2).png", "images/f(v2).png"),
        ]
        for content, expected, checked_path in cases:
            with self.subTest(content=content):
                with mock.patch.object(docs_fetch_versions, "git_path_exists", return_value=True) as exists:
                    self.assertEqual(fix(content, "README.md"), expected)
                # The whole path, not the part before ")", is checked at the tag.
                self.assertEqual({c.args for c in exists.call_args_list}, {("v1.2.3", checked_path)})

    def test_keeps_titles_and_text_after_targets(self) -> None:
        cases = [
            ('[x](docs/usage.md (Usage))', '[x](usage.md (Usage))'),
            ("[x](docs/usage.md) (see above)", "[x](usage.md) (see above)"),
        ]
        for content, expected in cases:
            with self.subTest(content=content):
                self.assertEqual(fix(content, "README.md"), expected)

    def test_rewrites_angle_wrapped_targets(self) -> None:
        cases = [
            ("[x](<docs/usage.md>)", "[x](<usage.md>)"),
            ('[x](<docs/usage.md#a> "Usage")', '[x](<usage.md#a> "Usage")'),
            ("[x](<docs/my page.md>)", f"[x](<{BLOB}/docs/my page.md>)"),
            ("![d](<docs/flow.png>)", f"![d](<{RAW}/docs/flow.png>)"),
            ("[x](<https://example.com/a.md>)", "[x](<https://example.com/a.md>)"),
            ("[u]: <docs/usage.md>", "[u]: <usage.md>"),
            ("[u]: <https://example.com/a.md>", "[u]: <https://example.com/a.md>"),
            ('[u]: <https://example.com/a.md> "A"', '[u]: <https://example.com/a.md> "A"'),
        ]
        for content, expected in cases:
            with self.subTest(content=content):
                self.assertEqual(fix(content, "README.md"), expected)

    def test_points_reference_images_at_raw_files(self) -> None:
        img = f"![d]({RAW}/docs/images/flow.png)"
        img_def = f"[img]: {BLOB}/docs/images/flow.png"
        cases = [
            ("![d][img]\n\n[img]: images/flow.png", f"{img}\n\n{img_def}"),
            ("[img]: images/flow.png\n\n![d][img]", f"{img_def}\n\n{img}"),
            ("![img][]\n\n[img]: images/flow.png", f"![img]({RAW}/docs/images/flow.png)\n\n{img_def}"),
            ("![img]\n\n[img]: images/flow.png", f"![img]({RAW}/docs/images/flow.png)\n\n{img_def}"),
            ("![d][My  Img]\n\n[my img]: images/flow.png", f"{img}\n\n[my img]: {BLOB}/docs/images/flow.png"),
            ('![d][img]\n\n[img]: images/flow.png "Flow"', f'![d]({RAW}/docs/images/flow.png "Flow")\n\n{img_def} "Flow"'),
            # A link sharing the image's definition keeps the blob URL.
            ("![d][img] [view][img]\n\n[img]: images/flow.png", f"{img} [view][img]\n\n{img_def}"),
            # An escaped "!" is literal text before a link; an escaped backslash is not.
            ("\\![img]\n\n[img]: images/flow.png", f"\\![img]\n\n{img_def}"),
            ("\\\\![d][img]\n\n[img]: images/flow.png", f"\\\\{img}\n\n{img_def}"),
            # Image syntax shown as code, and labels with no definition, are left alone.
            ("`![d][img]`\n\n[img]: images/flow.png", f"`![d][img]`\n\n{img_def}"),
            ("```\n![d][img]\n```\n[img]: images/flow.png", f"```\n![d][img]\n```\n{img_def}"),
            ("![d][nope]", "![d][nope]"),
            # A definition cannot interrupt a paragraph: it is plain text there.
            ("![d][img]\n[img]: images/flow.png", "![d][img]\n[img]: images/flow.png"),
        ]
        for content, expected in cases:
            with self.subTest(content=content):
                self.assertEqual(fix(content, "docs/usage.md"), expected)

    def test_rewrites_images_inside_links(self) -> None:
        cases = [
            ("[![CI](docs/ci.svg)](docs/usage.md)", f"[![CI]({RAW}/docs/ci.svg)](usage.md)"),
            ("[![CI][ci]](docs/usage.md)\n\n[ci]: docs/ci.svg", f"[![CI]({RAW}/docs/ci.svg)](usage.md)\n\n[ci]: {BLOB}/docs/ci.svg"),
            ("[![CI](https://example.com/ci.svg)](docs/usage.md)", "[![CI](https://example.com/ci.svg)](usage.md)"),
        ]
        for content, expected in cases:
            with self.subTest(content=content):
                self.assertEqual(fix(content, "README.md"), expected)

    def test_rewrites_reference_definitions_but_not_footnotes(self) -> None:
        content = "[usage]: docs/usage.md\n[^note]: docs/usage.md"
        self.assertEqual(fix(content, "README.md"), "[usage]: usage.md\n[^note]: docs/usage.md")

    def test_rewrites_reference_definitions_only_where_commonmark_allows(self) -> None:
        cases = [
            ("# Title\n[u]: docs/usage.md", "# Title\n[u]: usage.md"),
            ("Text\n\n[u]: docs/usage.md\n[c]: docs/configuration.md", "Text\n\n[u]: usage.md\n[c]: configuration.md"),
            ("Usage\n=====\n[u]: docs/usage.md", "Usage\n=====\n[u]: usage.md"),
            ("Usage\n---\n[u]: docs/usage.md", "Usage\n---\n[u]: usage.md"),
            ("Text\n\n***\n[u]: docs/usage.md", "Text\n\n***\n[u]: usage.md"),
            ("Text\n[u]: docs/usage.md", "Text\n[u]: docs/usage.md"),
            # After a blank line, "===" is paragraph text, not a heading underline.
            ("Text\n\n===\n[u]: docs/usage.md", "Text\n\n===\n[u]: docs/usage.md"),
        ]
        for content, expected in cases:
            with self.subTest(content=content):
                self.assertEqual(fix(content, "README.md"), expected)

    def test_keeps_spaces_around_targets(self) -> None:
        cases = [
            ("[Overview](README.md )", "[Overview](overview.md )"),
            ('[x]( docs/usage.md "T" )', '[x]( usage.md "T" )'),
        ]
        for content, expected in cases:
            with self.subTest(content=content):
                self.assertEqual(fix(content, "RELEASE.md"), expected)

    def test_keeps_query_strings_out_of_paths(self) -> None:
        with mock.patch.object(docs_fetch_versions, "git_path_exists", return_value=True) as exists:
            self.assertEqual(
                fix("[r](RELEASE.md?view=1#release-process) [c](CODE_OF_CONDUCT.md?plain=1)", "CONTRIBUTING.md"),
                f"[r](release.md?view=1#release-process) [c]({BLOB}/CODE_OF_CONDUCT.md?plain=1)",
            )
        self.assertEqual({c.args for c in exists.call_args_list}, {("v1.2.3", "CODE_OF_CONDUCT.md")})

    def test_mdx_fixes_leave_inline_code_alone(self) -> None:
        self.assertEqual(
            fix("Uses `<500 MB` RAM, <1% CPU, see `<https://example.com>`.", "README.md"),
            "Uses `<500 MB` RAM, &lt;1% CPU, see `<https://example.com>`.",
        )


class StagedHeadDocsTest(unittest.TestCase):
    """Stage the committed docs at HEAD and check every relative link resolves."""

    def setUp(self) -> None:
        result = subprocess.run(
            ["git", "rev-parse", "--verify", "HEAD"],
            capture_output=True,
            cwd=docs_fetch_versions.REPO_ROOT,
        )
        if result.returncode != 0:
            self.skipTest("not running inside a git checkout")

    def test_relative_links_resolve_to_staged_pages(self) -> None:
        with tempfile.TemporaryDirectory() as temp_dir:
            stderr = io.StringIO()
            with (
                mock.patch.object(docs_fetch_versions, "VERSIONS_DIR", Path(temp_dir)),
                contextlib.redirect_stderr(stderr),
            ):
                files = docs_fetch_versions.fetch_version("head", "HEAD")

            # Links to repo files outside the site become GitHub URLs, so a
            # broken one only shows up as a staging warning.
            self.assertEqual(stderr.getvalue(), "")

            content_dir = Path(temp_dir, "head-content")
            self.assertIn("overview.md", files)
            for filename in files:
                lines = docs_fetch_versions.mark_fenced_code((content_dir / filename).read_text())
                definitions = docs_fetch_versions.reference_definition_lines(lines)
                for lineno, ((line, in_code_block), is_definition) in enumerate(zip(lines, definitions), 1):
                    if in_code_block:
                        continue
                    code_spans = [m.span() for m in docs_fetch_versions.CODE_SPAN_RE.finditer(line)]
                    targets = [
                        m.group("target")
                        for m in docs_fetch_versions.INLINE_LINK_RE.finditer(line)
                        if not any(start < m.start() < end for start, end in code_spans)
                        and not (not m.group("bang") and docs_fetch_versions.is_escaped(line, m.start()))
                    ]
                    if is_definition:
                        targets += [m.group("target") for m in docs_fetch_versions.REFERENCE_DEF_RE.finditer(line)]
                    for target in targets:
                        target = target.removeprefix("<").removesuffix(">")
                        if target.startswith(("#", "/")) or docs_fetch_versions.URL_SCHEME_RE.match(target):
                            continue
                        with self.subTest(page=filename, line=lineno, target=target):
                            self.assertIn(re.split(r"[?#]", target)[0], files)


if __name__ == "__main__":
    unittest.main()
