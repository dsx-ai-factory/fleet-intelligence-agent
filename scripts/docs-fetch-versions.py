#!/usr/bin/env python3
# SPDX-FileCopyrightText: Copyright (c) 2025 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: Apache-2.0
"""
Fetch versioned agent docs from git tags for Fern local preview and CI publishing.

Reads fern/kept-versions.json to determine how many major.minor version groups
to keep, discovers the latest patch tag per group, and stages each version's
docs under fern/versions/<major.minor>-content/. Generates a Fern nav YML for
each version and writes fern/versions/manifest.json for the publish workflow.

Usage:
    # Fetch version content, preview HEAD docs only (no version selector):
    python3 scripts/docs-fetch-versions.py
    fern docs dev

    # Fetch version content and enable the version selector in local preview:
    python3 scripts/docs-fetch-versions.py --patch-fern-docs
    fern docs dev
    git checkout fern/docs.yml   # restore when done

    # Print discovered versions without fetching:
    python3 scripts/docs-fetch-versions.py --list
"""

from __future__ import annotations

import argparse
import functools
import io
import json
import posixpath
import re
import shutil
import subprocess
import sys
import tarfile
from collections import defaultdict
from pathlib import Path

REPO_ROOT = Path(__file__).parent.parent
FERN_DIR = REPO_ROOT / "fern"
VERSIONS_DIR = FERN_DIR / "versions"
GITHUB_REPO_URL = "https://github.com/dsx-ai-factory/fleet-intelligence-agent"

# Link target: <angle-wrapped> (may contain spaces) or bare. A bare target may
# contain balanced parentheses, one level deep (e.g. images/flow(v2).png).
_TARGET = r"(?P<target><[^<>\n]*>|(?:[^()\s<]|\([^()\s]*\))(?:[^()\s]|\([^()\s]*\))*)"
# Link or image text; may contain one level of nested brackets (e.g. [`a[0]`](x)).
_TEXT = r"(?P<text>(?:[^\[\]]|\[[^\[\]]*\])*)"
# Inline link or image: [text](target) with an optional "title", 'title', or
# (title), and optional spaces around the target and title.
INLINE_LINK_RE = re.compile(
    rf"(?P<bang>!?)\[{_TEXT}\]"
    rf'''\((?P<pre>\s*){_TARGET}(?P<title>\s+(?:"[^"]*"|'[^']*'|\([^()]*\)))?(?P<post>\s*)\)'''
)
# Reference-style image: ![text][label], ![text][], or ![text]. Expanded into
# an inline image so it can get a raw file URL while links sharing the same
# reference definition keep a blob URL.
IMAGE_REF_RE = re.compile(rf"!\[{_TEXT}\](?!\()(?:\[(?P<label>[^\[\]]*)\])?")
# Inline code span: a backtick run closed by the next run of the same length.
CODE_SPAN_RE = re.compile(r"(?<!`)(?P<ticks>`+)(?!`).*?(?<!`)(?P=ticks)(?!`)")
# Code fence line: 3+ backticks or tildes. Indentation is not limited to 3
# spaces because fences inside list items are indented further.
FENCE_RE = re.compile(r"^\s*(?P<marker>`{3,}|~{3,})(?P<rest>.*)$")
# Reference-style link definition: [label]: target. Footnotes ([^x]:) excluded.
REFERENCE_DEF_RE = re.compile(
    r"^(?P<lead> {0,3}\[(?P<label>[^\]^][^\]]*)\]:\s*)(?P<target><[^<>\n]*>|\S+)"
    r'''(?P<title>\s+(?:"[^"]*"|'[^']*'|\([^()]*\)))?'''
)
URL_SCHEME_RE = re.compile(r"^[A-Za-z][A-Za-z0-9+.-]*:")
# Lines that end a paragraph: a heading underline (after text) and a thematic
# break such as *** or ---.
SETEXT_UNDERLINE_RE = re.compile(r"^ {0,3}(?:=+|-+)[ \t]*$")
THEMATIC_BREAK_RE = re.compile(r"^ {0,3}([-*_])(?:[ \t]*\1){2,}[ \t]*$")

SPDX = (
    "# SPDX-FileCopyrightText: Copyright (c) 2025 NVIDIA CORPORATION & AFFILIATES."
    " All rights reserved.\n"
    "# SPDX-License-Identifier: Apache-2.0\n\n"
)

# Human-readable page titles. Files not listed here fall back to title-casing
# the filename stem (e.g. "troubleshooting.md" → "Troubleshooting").
TITLE_MAP: dict[str, str] = {
    "overview.md": "Overview",
    "architecture.md": "Architecture",
    "usage.md": "Usage",
    "configuration.md": "Configuration",
    "install-deb.md": "DEB Installation",
    "install-rpm.md": "RPM Installation",
    "install-helm.md": "Helm Installation",
    "development.md": "Development",
    "release.md": "Release Process",
    "contributing.md": "Contributing",
}

# Preferred page order. Files absent from this list are appended alphabetically.
PAGE_ORDER = [
    "overview.md",
    "architecture.md",
    "usage.md",
    "configuration.md",
    "install-deb.md",
    "install-rpm.md",
    "install-helm.md",
    "development.md",
    "release.md",
    "contributing.md",
]

# Root-level files mirrored into fern/docs.yml's HEAD navigation as pages
# (Overview <- README.md, Release Process <- RELEASE.md, and
# Contributing <- CONTRIBUTING.md). Mapped to the staged filename so slugs
# match the HEAD nav (slug = filename stem).
ROOT_PAGES: list[tuple[str, str]] = [
    ("README.md", "overview.md"),
    ("RELEASE.md", "release.md"),
    ("CONTRIBUTING.md", "contributing.md"),
]


def get_title(filename: str) -> str:
    if filename in TITLE_MAP:
        return TITLE_MAP[filename]
    return filename.removesuffix(".md").replace("-", " ").title()


def sort_files(files: list[str]) -> list[str]:
    ordered = [f for f in PAGE_ORDER if f in files]
    remaining = sorted(f for f in files if f not in PAGE_ORDER)
    return ordered + remaining


def rewrite_link_target(
    target: str,
    source_path: str,
    staged_pages: dict[str, str],
    tag: str,
    is_image: bool = False,
) -> str:
    """
    Rewrite a relative link target for the flattened versioned layout.

    `source_path` is the repo path of the file containing the link (e.g.
    "README.md" or "docs/usage.md"). `staged_pages` maps repo paths of staged
    pages to their staged filenames. Links to staged pages become links to the
    staged filename; links to anything else in the repo become GitHub URLs at
    `tag`, since those files are not part of the published site.
    """
    if target.startswith("<") and target.endswith(">"):
        inner = rewrite_link_target(target[1:-1], source_path, staged_pages, tag, is_image)
        return f"<{inner}>"
    if target.startswith(("#", "/")) or URL_SCHEME_RE.match(target):
        return target

    # Keep any ?query and #fragment as they are; only the path is resolved.
    split = min((i for i in (target.find("?"), target.find("#")) if i != -1), default=len(target))
    path, suffix = target[:split], target[split:]
    resolved = posixpath.normpath(posixpath.join(posixpath.dirname(source_path), path))
    if resolved == ".." or resolved.startswith("../"):
        print(
            f"  WARNING: {source_path}: link target {target!r} is outside the repository",
            file=sys.stderr,
        )
        return target

    if not is_image and resolved in staged_pages:
        return staged_pages[resolved] + suffix

    if not git_path_exists(tag, resolved):
        print(
            f"  WARNING: {source_path}: link target {target!r} does not exist at {tag}",
            file=sys.stderr,
        )

    kind = "raw" if is_image else "blob"
    return f"{GITHUB_REPO_URL}/{kind}/{tag}/{resolved}{suffix}"


def normalize_label(label: str) -> str:
    """Normalize a reference label for matching: labels are case-insensitive and
    treat runs of whitespace as one space."""
    return " ".join(label.split()).casefold()


def is_escaped(text: str, pos: int) -> bool:
    """Return whether the character at `pos` follows an odd number of backslashes."""
    backslashes = len(text[:pos]) - len(text[:pos].rstrip("\\"))
    return backslashes % 2 == 1


def rewrite_links(
    line: str,
    source_path: str,
    staged_pages: dict[str, str],
    tag: str,
    ref_defs: dict[str, tuple[str, str]],
    is_definition: bool = False,
) -> str:
    """
    Rewrite relative link targets in one line, leaving inline code spans alone.
    `ref_defs` maps normalized reference labels to their original (target,
    title); reference-style images are expanded into inline images with them.
    `is_definition` says whether the line is a reference definition (see
    reference_definition_lines).
    """

    def image_ref(m: re.Match[str]) -> str:
        label = normalize_label(m.group("label") or m.group("text"))
        if (
            label not in ref_defs
            or is_escaped(m.string, m.start())  # \![x] is "!" and a link
            or any(start < m.start() < end for start, end in code_spans)
        ):
            return m.group(0)
        target, title = ref_defs[label]
        return f'![{m.group("text")}]({target}{title})'

    def inline(m: re.Match[str]) -> str:
        if any(start < m.start() < end for start, end in code_spans):
            return m.group(0)  # link syntax shown inside `code`
        is_image = bool(m.group("bang"))
        if is_escaped(m.string, m.start()):
            if not is_image:
                return m.group(0)  # \[x](y) is literal text, not a link
            is_image = False  # \![x](y) is "!" and a link
        new_target = rewrite_link_target(
            m.group("target"), source_path, staged_pages, tag, is_image=is_image
        )
        # The text may hold an image, e.g. a badge: [![CI](docs/ci.svg)](docs/ci.md)
        new_text = rewrite_links(m.group("text"), source_path, staged_pages, tag, ref_defs)
        return (
            f'{m.group("bang")}[{new_text}]'
            f'({m.group("pre")}{new_target}{m.group("title") or ""}{m.group("post")})'
        )

    def reference(m: re.Match[str]) -> str:
        new_target = rewrite_link_target(m.group("target"), source_path, staged_pages, tag)
        return m.group("lead") + new_target + (m.group("title") or "")

    if is_definition:
        line = REFERENCE_DEF_RE.sub(reference, line)
    code_spans = [m.span() for m in CODE_SPAN_RE.finditer(line)]
    line = IMAGE_REF_RE.sub(image_ref, line)
    code_spans = [m.span() for m in CODE_SPAN_RE.finditer(line)]
    return INLINE_LINK_RE.sub(inline, line)


def mark_fenced_code(content: str) -> list[tuple[str, bool]]:
    """
    Split markdown into lines, each paired with whether it belongs to a fenced
    code block (fence lines included). A fence closes only on the same marker
    character, at least as long as the opening run, with nothing after it.
    """
    result = []
    open_fence: str | None = None
    for line in content.split("\n"):
        m = FENCE_RE.match(line)
        if open_fence is not None:
            result.append((line, True))
            if (
                m
                and m.group("marker")[0] == open_fence[0]
                and len(m.group("marker")) >= len(open_fence)
                and not m.group("rest").strip()
            ):
                open_fence = None
        elif m and not (m.group("marker")[0] == "`" and "`" in m.group("rest")):
            # A backtick fence's info string cannot contain backticks;
            # ```x``` on one line is inline code, not a fence.
            open_fence = m.group("marker")
            result.append((line, True))
        else:
            result.append((line, False))
    return result


def reference_definition_lines(lines: list[tuple[str, bool]]) -> list[bool]:
    """
    Return, for each line, whether it is a reference definition. A definition
    cannot interrupt a paragraph, so text like "[x]: y" directly after a
    paragraph line is plain text. It can follow a blank line, a heading
    (including a === or --- underline), a thematic break, a code fence, or
    another definition.
    """
    result = []
    previous_allows = True  # start of file
    previous_is_text = False
    for line, in_code_block in lines:
        is_def = not in_code_block and previous_allows and REFERENCE_DEF_RE.match(line) is not None
        result.append(is_def)
        ends_block = THEMATIC_BREAK_RE.match(line) or (previous_is_text and SETEXT_UNDERLINE_RE.match(line))
        previous_allows = (
            in_code_block or is_def or not line.strip() or line.lstrip().startswith("#") or bool(ends_block)
        )
        previous_is_text = not previous_allows
    return result


def fix_mdx(content: str, source_path: str, staged_pages: dict[str, str], tag: str) -> str:
    """
    Prepare one markdown file for the versioned Fern layout, skipping fenced
    code blocks: apply MDX safety fixes and rewrite relative links (see
    rewrite_link_target).
    """
    lines = mark_fenced_code(content)
    definitions = reference_definition_lines(lines)

    # Reference definitions can come before or after the images that use
    # them, so collect them from the whole file first. The first definition of
    # a label wins, as in CommonMark.
    ref_defs: dict[str, tuple[str, str]] = {}
    for (line, _), is_definition in zip(lines, definitions):
        m = REFERENCE_DEF_RE.match(line)
        if is_definition and m:
            ref_defs.setdefault(normalize_label(m.group("label")), (m.group("target"), m.group("title") or ""))

    result = []
    for (line, in_code_block), is_definition in zip(lines, definitions):
        if not in_code_block:
            # Text shown inside `code` is literal in MDX, so the MDX fixes
            # below must not change it.
            code_spans = [m.span() for m in CODE_SPAN_RE.finditer(line)]
            # <https://...> autolinks → [url](url). Not angle-wrapped link
            # targets like [x]( <https://...> ) or [x]: <https://...>, which
            # are already links.
            protected = code_spans + [m.span("target") for m in INLINE_LINK_RE.finditer(line)]
            ref = REFERENCE_DEF_RE.match(line)
            if is_definition and ref:
                protected.append(ref.span("target"))
            line = re.sub(
                r"<(https://[^\s>]+)>",
                lambda m: (
                    m.group(0)
                    if any(start <= m.start() < end for start, end in protected)
                    else f"[{m.group(1)}]({m.group(1)})"
                ),
                line,
            )
            # Bare <digit → &lt;digit (e.g. <500MB, <1%), outside `code`.
            code_spans = [m.span() for m in CODE_SPAN_RE.finditer(line)]
            line = re.sub(
                r"<(\d)",
                lambda m: (
                    m.group(0)
                    if any(start < m.start() < end for start, end in code_spans)
                    else f"&lt;{m.group(1)}"
                ),
                line,
            )
            # Pages are flattened and root pages renamed when staged, so
            # relative links written for the repo layout must be rewritten.
            line = rewrite_links(line, source_path, staged_pages, tag, ref_defs, is_definition)
        result.append(line)
    return "\n".join(result)


def get_git_file(tag: str, path: str) -> str | None:
    """Return the content of `path` at `tag`, or None if it doesn't exist there."""
    result = subprocess.run(
        ["git", "show", f"{tag}:{path}"],
        capture_output=True,
        text=True,
        cwd=REPO_ROOT,
    )
    if result.returncode != 0:
        return None
    return result.stdout


@functools.lru_cache(maxsize=None)
def git_path_exists(tag: str, path: str) -> bool:
    """Return whether `path` (a file or directory) exists at `tag`."""
    result = subprocess.run(
        ["git", "cat-file", "-e", f"{tag}:{path}"],
        capture_output=True,
        cwd=REPO_ROOT,
    )
    return result.returncode == 0


def discover_versions(keep: int) -> list[tuple[str, str]]:
    """
    Return [(major.minor, tag), ...] for the top `keep` major.minor groups,
    each pinned to their highest patch release tag (pre-releases excluded).
    """
    result = subprocess.run(
        ["git", "tag", "--list", "v[0-9]*.[0-9]*.[0-9]*"],
        capture_output=True,
        text=True,
        cwd=REPO_ROOT,
        check=True,
    )
    groups: dict[tuple[int, int], list[tuple[int, str]]] = defaultdict(list)
    for tag in result.stdout.splitlines():
        tag = tag.strip()
        m = re.match(r"^v(\d+)\.(\d+)\.(\d+)$", tag)  # no pre-release suffix
        if m:
            major, minor, patch = int(m.group(1)), int(m.group(2)), int(m.group(3))
            groups[(major, minor)].append((patch, tag))

    best: dict[tuple[int, int], str] = {}
    for (major, minor), patches in groups.items():
        patches.sort(reverse=True)
        best[(major, minor)] = patches[0][1]

    top_groups = sorted(best.keys(), reverse=True)[:keep]
    return [(f"{maj}.{min_}", best[(maj, min_)]) for maj, min_ in top_groups]


def fetch_version(version_label: str, tag: str) -> list[str]:
    """
    Extract docs from a git tag into fern/versions/<version_label>-content/.
    Applies MDX safety fixes and rewrites relative links in all .md files.
    Returns the sorted list of .md filenames fetched.
    """
    content_dir = VERSIONS_DIR / f"{version_label}-content"
    if content_dir.exists():
        shutil.rmtree(content_dir)
    content_dir.mkdir(parents=True)

    archive_result = subprocess.run(
        ["git", "archive", tag, "--", "docs/"],
        capture_output=True,
        cwd=REPO_ROOT,
        check=True,
    )
    with tarfile.open(fileobj=io.BytesIO(archive_result.stdout)) as tar:
        tar.extractall(content_dir)

    # Collect every page before writing any: rewriting links needs the full
    # map of repo path -> staged filename for this tag.
    pages: list[tuple[str, str, str]] = []  # (repo path, staged filename, content)

    # git archive preserves the docs/ prefix — flatten it
    docs_subdir = content_dir / "docs"
    if docs_subdir.is_dir():
        for src in sorted(docs_subdir.iterdir()):
            if src.is_file() and src.suffix == ".md":
                pages.append((f"docs/{src.name}", src.name, src.read_text()))
        shutil.rmtree(docs_subdir)

    for src_name, dest_name in ROOT_PAGES:
        content = get_git_file(tag, src_name)
        if content is not None:
            pages.append((src_name, dest_name, content))

    staged_pages = {repo_path: dest for repo_path, dest, _ in pages}
    for repo_path, dest, content in pages:
        (content_dir / dest).write_text(fix_mdx(content, repo_path, staged_pages, tag))

    return sort_files([dest for _, dest, _ in pages])


def generate_nav_yml(version_label: str, md_files: list[str]) -> str:
    """Generate a Fern navigation YML for a version's staged content."""
    content_prefix = f"{version_label}-content"
    lines = [SPDX + "navigation:"]
    for filename in md_files:
        title = get_title(filename)
        slug = filename.removesuffix(".md")
        lines.append(f"  - page: {title}")
        lines.append(f"    path: {content_prefix}/{filename}")
        lines.append(f"    slug: {slug}")
    return "\n".join(lines) + "\n"


def patch_fern_docs_yml(manifest: list[dict]) -> None:
    """
    Replace the navigation: block in fern/docs.yml with a versions: block
    built from the fetched manifest, enabling the version selector in
    `fern docs dev`. Modifies fern/docs.yml in place — restore with:
        git checkout fern/docs.yml
    """
    docs_yml = FERN_DIR / "docs.yml"
    versions_lines = ["versions:"]
    for v in manifest:
        versions_lines += [
            f'  - display-name: "{v["display_name"]}"',
            f'    path: {v["nav_path"]}',
            f'    slug: "{v["slug"]}"',
        ]
    versions_block = "\n".join(versions_lines) + "\n"
    content = docs_yml.read_text()
    patched = re.sub(
        r"^navigation:(\n  .*)*\n",
        versions_block,
        content,
        flags=re.MULTILINE,
    )
    docs_yml.write_text(patched)


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument(
        "--list",
        action="store_true",
        help="Print the versions that would be fetched without fetching them.",
    )
    parser.add_argument(
        "--patch-fern-docs",
        action="store_true",
        help=(
            "After fetching, patch fern/docs.yml to use a versions: block so "
            "the version selector appears in `fern docs dev`. "
            "Restore with: git checkout fern/docs.yml"
        ),
    )
    args = parser.parse_args()

    config = json.loads((FERN_DIR / "kept-versions.json").read_text())
    keep: int = config["keep"]

    versions = discover_versions(keep)
    if not versions:
        print("ERROR: No stable release tags found (expected vMAJOR.MINOR.PATCH).", file=sys.stderr)
        sys.exit(1)

    print(f"Found {len(versions)} version group(s) to keep (keep={keep}):")
    for i, (label, tag) in enumerate(versions):
        marker = " [current]" if i == 0 else ""
        print(f"  {label}{marker}  ← {tag}")

    if args.list:
        return

    VERSIONS_DIR.mkdir(parents=True, exist_ok=True)

    manifest = []
    for i, (version_label, tag) in enumerate(versions):
        print(f"\nFetching {version_label} from {tag}...")
        md_files = fetch_version(version_label, tag)

        nav_yml = generate_nav_yml(version_label, md_files)
        nav_path = VERSIONS_DIR / f"{version_label}.yml"
        nav_path.write_text(nav_yml)

        is_current = i == 0
        display_name = f"{version_label} (Current)" if is_current else version_label
        manifest.append(
            {
                "version_label": version_label,
                "tag": tag,
                "display_name": display_name,
                "nav_path": f"versions/{version_label}.yml",
                "slug": version_label,
            }
        )
        print(f"  → {len(md_files)} pages staged, nav → fern/versions/{version_label}.yml")

    manifest_path = VERSIONS_DIR / "manifest.json"
    manifest_path.write_text(json.dumps(manifest, indent=2) + "\n")

    print(f"\nManifest written to {manifest_path.relative_to(REPO_ROOT)}")

    if args.patch_fern_docs:
        patch_fern_docs_yml(manifest)
        print(
            "\nfern/docs.yml patched — version selector is active.\n"
            "Run `fern docs dev` to preview, then restore with:\n"
            "  git checkout fern/docs.yml"
        )
    else:
        print("\nRun `fern docs dev` to preview HEAD docs.")
        print("Add --patch-fern-docs to also enable the version selector.")


if __name__ == "__main__":
    main()
