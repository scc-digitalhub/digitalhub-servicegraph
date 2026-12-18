# SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
#
# SPDX-License-Identifier: Apache-2.0

"""MkDocs hook: builds the pages of the documentation site from README.md and
from the READMEs of the examples, so that those files stay the only source.

- README.md is cut at its headings (see PAGES); each part becomes a page, with
  its headings raised so that the first one is the page title.
- examples/README.md becomes the examples index, and examples/<name>/README.md
  the page examples/<name>.md. The Examples entry of the navigation is filled
  in from the table of examples/README.md.
- Links between README sections become links between pages; links to files of
  the repository (YAML, scripts, other READMEs) point to GitHub.
- Lists are re-indented for Python-Markdown (four spaces per level, a blank
  line before a list), so that they render as they do on GitHub.

Nothing is written to disk: the pages exist only in the build.
"""

from __future__ import annotations

import os
import posixpath
import re
from dataclasses import dataclass, field

from mkdocs.structure.files import File

REPO_URL = "https://github.com/scc-digitalhub/digitalhub-servicegraph"
BRANCH = "main"

# README headings that start a page, in README order: heading text -> page.
# Every "## " heading must appear here; None drops the section from the site.
# A page that collects several sections takes the title given in TITLES.
PAGES: dict[str, str | None] = {
    "Service Graph": None,
    "Description": None,  # the home page is docs/site/index.md
    "Installation": "getting-started/installation.md",
    "Build Variants": "getting-started/build-variants.md",
    "Sources": "reference/sources/index.md",
    "HTTP Source": "reference/sources/http.md",
    "WebSocket Source": "reference/sources/websocket.md",
    "MJPEG Source": "reference/sources/mjpeg.md",
    "RTSP Source": "reference/sources/rtsp.md",
    "Sinks": "reference/sinks/index.md",
    "Webhook Sink": "reference/sinks/webhook.md",
    "WebSocket Sink": "reference/sinks/websocket.md",
    "MJPEG Sink": "reference/sinks/mjpeg.md",
    "Stdout Sink": "reference/sinks/stdout.md",
    "File Sink": "reference/sinks/file.md",
    "Ignore Sink": "reference/sinks/ignore.md",
    "Errorlog Sink": "reference/sinks/errorlog.md",
    "Flow Nodes": "reference/nodes/index.md",
    "Sequence Node": "reference/nodes/sequence.md",
    "Ensemble Node": "reference/nodes/ensemble.md",
    "Switch Node": "reference/nodes/switch.md",
    "Foreach Node": "reference/nodes/foreach.md",
    "Node queue": "reference/nodes/queue.md",
    "Service Node": "reference/nodes/service/index.md",
    "HTTP Service": "reference/nodes/service/http.md",
    "OpenInference Node": "reference/nodes/service/openinference.md",
    "OpenAI Node": "reference/nodes/service/openai.md",
    "WebSocket Service": "reference/nodes/service/websocket.md",
    "Transform Node": "reference/nodes/service/transform.md",
    "Media Node": "reference/nodes/service/media.md",
    "Expressions": "reference/expressions.md",
    "Template Processing": "reference/templates.md",
    "Events and correlation": "guide/events.md",
    "Error handling": "guide/error-handling.md",
    "Configuration YAML Structure": "guide/configuration.md",
    "Runtime Parameters": "guide/runtime-parameters.md",
    "Environment Variable Interpolation": "guide/environment-variables.md",
    "Strict Configuration Validation": "guide/strict-validation.md",
    "Validating a Configuration": "getting-started/validation.md",
    "Operations": "guide/operations.md",
    "Quick Start": "getting-started/quick-start.md",
    "Visual Service Graph Designer": "guide/designer.md",
    "Generating Graphs with a Coding Agent": "guide/agent.md",
    "Examples": None,  # the examples index is examples/README.md
    "Security Policy": "about.md",
    "Contributing": "about.md",
    "Authors": "about.md",
    "Copyright and license": "about.md",
}

# Pages built from several README sections: their title, and the sections keep
# their own level below it.
TITLES = {"about.md": "About"}

EXAMPLES_DIR = "examples"
EXAMPLES_PAGE_DIR = "examples"

FENCE_RE = re.compile(r"^(\s*)(`{3,}|~{3,})")
HEADING_RE = re.compile(r"^(#{1,6})\s+(.*?)\s*#*\s*$")
LIST_RE = re.compile(r"^(\s*)([-*+]|\d{1,9}[.)])(\s+)(.*)$")
LINK_RE = re.compile(r"(\]\()(<[^>]*>|[^)\s]+)((?:\s+\"[^\"]*\")?\))")
SCHEME_RE = re.compile(r"^[a-zA-Z][a-zA-Z0-9+.-]*:")


def slugify(text: str) -> str:
    """GitHub's heading anchors; pymdownx.slugs.slugify(case=lower), which the
    site uses for its headings, gives the same result for these headings."""
    text = re.sub(r"<[^>]+>", "", text)
    text = re.sub(r"[`*_]|\[([^\]]*)\]\([^)]*\)", lambda m: m.group(1) or "", text)
    text = text.strip().lower()
    text = re.sub(r"[^\w\- ]", "", text)
    return text.replace(" ", "-")


# ─── Markdown helpers ─────────────────────────────────────────────────────────


def outside_fences(lines: list[str]):
    """Yields (index, line, in_fence) for every line."""
    fence = None
    for i, line in enumerate(lines):
        m = FENCE_RE.match(line)
        if fence is None and m:
            fence = m.group(2)[0] * 3
            yield i, line, True
        elif fence is not None:
            if line.strip().startswith(fence):
                fence = None
            yield i, line, True
        else:
            yield i, line, False


def indent_of(line: str) -> int:
    return len(line.expandtabs(4)) - len(line.expandtabs(4).lstrip(" "))


def normalize_lists(text: str) -> str:
    """Re-indents lists the CommonMark way of GitHub into the four-space way of
    Python-Markdown, and puts a blank line before a list or a table that follows
    a paragraph."""
    out: list[str] = []
    stack: list[tuple[int, int]] = []  # (content column in source, in output)
    fence: tuple[str, int, int] | None = None  # (marker, source indent, output indent)
    prev_blank = True
    prev_table = False

    def mapped(indent: int) -> int:
        if not stack:
            return indent
        src, dst = stack[-1]
        return dst + (indent - src)

    for raw in text.split("\n"):
        line = raw.expandtabs(4)
        if fence is not None:
            marker, src, dst = fence
            stripped = line[min(src, indent_of(line)):]
            out.append(" " * dst + stripped if line.strip() else "")
            if line.strip().startswith(marker):
                fence = None
            prev_blank = False
            continue
        if not line.strip():
            out.append("")
            prev_blank = True
            prev_table = False
            continue

        indent = indent_of(line)
        item = LIST_RE.match(line)
        lazy = not item and not prev_blank and stack and indent < stack[-1][0]
        if not lazy:
            while stack and indent < stack[-1][0]:
                stack.pop()

        new_indent = mapped(indent) if not lazy else indent
        fm = FENCE_RE.match(line)
        is_table = line.lstrip().startswith("|")

        if item:
            if not stack and not prev_blank:
                out.append("")
            marker, rest = item.group(2), item.group(4)
            src_content = indent + len(marker) + len(item.group(3))
            out.append(" " * new_indent + marker + " " + rest)
            stack.append((src_content, new_indent + 4))
        else:
            if is_table and not prev_blank and not prev_table:
                out.append("")
            out.append(" " * new_indent + line.lstrip(" "))
            if fm:
                fence = (fm.group(2)[0] * 3, indent, new_indent)
        prev_blank = False
        prev_table = is_table
    return "\n".join(out)


def shift_headings(text: str, shift: int) -> str:
    if shift == 0:
        return text
    lines = text.split("\n")
    for i, line, in_fence in outside_fences(lines):
        m = HEADING_RE.match(line)
        if m and not in_fence:
            level = max(1, len(m.group(1)) - shift)
            lines[i] = "#" * level + " " + m.group(2)
    return "\n".join(lines)


def rewrite_links(text: str, rewrite) -> str:
    lines = text.split("\n")
    for i, line, in_fence in outside_fences(lines):
        if not in_fence and "](" in line:
            lines[i] = LINK_RE.sub(lambda m: m.group(1) + rewrite(m.group(2)) + m.group(3), line)
    return "\n".join(lines)


# ─── The site ─────────────────────────────────────────────────────────────────


@dataclass
class Site:
    root: str
    pages: dict[str, list[str]] = field(default_factory=dict)  # page -> parts
    page_source: dict[str, str] = field(default_factory=dict)  # page -> repo file
    anchors: dict[str, tuple[str, str | None]] = field(default_factory=dict)
    examples: list[tuple[str, str]] = field(default_factory=list)  # (name, page)

    def github(self, repo_path: str) -> str:
        kind = "tree" if os.path.isdir(os.path.join(self.root, repo_path)) else "blob"
        return f"{REPO_URL}/{kind}/{BRANCH}/{repo_path}".rstrip("/")

    def example_page(self, repo_path: str) -> str | None:
        """The page of an example folder, of its README, or of the index."""
        parts = repo_path.strip("/").split("/")
        if parts[0] != EXAMPLES_DIR:
            return None
        if parts in ([EXAMPLES_DIR], [EXAMPLES_DIR, "README.md"]):
            return f"{EXAMPLES_PAGE_DIR}/index.md"
        name = parts[1]
        if (len(parts) == 2 or parts[2:] == ["README.md"]) and any(n == name for n, _ in self.examples):
            return f"{EXAMPLES_PAGE_DIR}/{name}.md"
        return None

    def target(self, source: str, page: str, href: str) -> str:
        """Where a link of `source` (a repo file) shown on `page` should go."""
        if href.startswith("<") and href.endswith(">"):
            href = href[1:-1]
        if SCHEME_RE.match(href) or href.startswith("//"):
            return href
        path, _, anchor = href.partition("#")
        if not path:
            repo_path = source
        else:
            repo_path = posixpath.normpath(posixpath.join(posixpath.dirname(source), path))
            if repo_path.startswith("../"):
                return href

        if repo_path == "README.md":
            if not anchor:
                dest, dest_anchor = "index.md", None
            elif anchor in self.anchors:
                dest, dest_anchor = self.anchors[anchor]
            else:
                return href if not path else self.github(repo_path) + f"#{anchor}"
        else:
            dest, dest_anchor = self.example_page(repo_path), anchor or None
            if dest is None:
                url = self.github(repo_path)
                return url + (f"#{anchor}" if anchor else "")
        if dest == page:
            return f"#{dest_anchor}" if dest_anchor else "#"
        rel = posixpath.relpath(dest, posixpath.dirname(page))
        return rel + (f"#{dest_anchor}" if dest_anchor else "")


def build_site(root: str) -> Site:
    site = Site(root=root)

    # The examples, in the order of the table of examples/README.md, then any
    # other folder with a README (shared services such as onnx-server).
    index = read(root, f"{EXAMPLES_DIR}/README.md")
    ordered = re.findall(r"^\|\s*\[[^\]]+\]\(([\w.-]+)/?\)", index, re.M)
    folders = sorted(
        d for d in os.listdir(os.path.join(root, EXAMPLES_DIR))
        if os.path.isfile(os.path.join(root, EXAMPLES_DIR, d, "README.md"))
    )
    names = [n for n in ordered if n in folders] + [n for n in folders if n not in ordered]
    site.examples = [(n, f"{EXAMPLES_PAGE_DIR}/{n}.md") for n in names]

    # README.md, cut at the headings of PAGES.
    readme = read(root, "README.md")
    lines = readme.split("\n")
    sections: list[tuple[str | None, int, list[str]]] = []  # (page, level, lines)
    current: str | None = None
    current_heading: str | None = None
    for _, line, in_fence in outside_fences(lines):
        m = None if in_fence else HEADING_RE.match(line)
        if m:
            level, title = len(m.group(1)), m.group(2)
            if title in PAGES:
                current, current_heading = PAGES[title], title
                sections.append((current, level, []))
            elif level <= 2:
                raise ValueError(f"README.md: section '{title}' is not in PAGES of {__file__}")
            if current is not None:
                slug = slugify(title)
                top = title == current_heading and current not in TITLES
                site.anchors.setdefault(slug, (current, None if top else slug))
        if sections:
            sections[-1][2].append(line)

    for page, level, body in sections:
        if page is None:
            continue
        shift = level - 2 if page in TITLES else level - 1
        if page not in site.pages:
            site.pages[page] = [f"# {TITLES[page]}\n"] if page in TITLES else []
            site.page_source[page] = "README.md"
        site.pages[page].append(shift_headings("\n".join(body), shift))

    # Section index pages list their child pages.
    for page in list(site.pages):
        if not page.endswith("/index.md"):
            continue
        folder = posixpath.dirname(page)
        children = [
            p for p in site.pages
            if p != page and posixpath.dirname(p) == folder
            or p.endswith("/index.md") and posixpath.dirname(posixpath.dirname(p)) == folder
        ]
        if children:
            items = "\n".join(
                f"- [{page_title(site.pages[c])}]({posixpath.relpath(c, folder)})" for c in children
            )
            site.pages[page].append(f"\n## In this section\n\n{items}\n")

    site.pages[f"{EXAMPLES_PAGE_DIR}/index.md"] = [index]
    site.page_source[f"{EXAMPLES_PAGE_DIR}/index.md"] = f"{EXAMPLES_DIR}/README.md"
    for name, page in site.examples:
        source = f"{EXAMPLES_DIR}/{name}/README.md"
        site.pages[page] = [read(root, source)]
        site.page_source[page] = source
    return site


def page_title(parts: list[str]) -> str:
    for line in "\n".join(parts).split("\n"):
        if line.startswith("# "):
            return line[2:].strip()
    return ""


def render(site: Site, page: str) -> str:
    source = site.page_source[page]
    text = "\n".join(site.pages[page])
    text = rewrite_links(text, lambda href: site.target(source, page, href))
    return normalize_lists(text)


def read(root: str, path: str) -> str:
    with open(os.path.join(root, path), encoding="utf-8") as f:
        return f.read()


# ─── MkDocs events ────────────────────────────────────────────────────────────

_site: Site | None = None


def _root(config) -> str:
    """The repository root: mkdocs.yml is in its docs/ folder."""
    return os.path.dirname(os.path.dirname(os.path.abspath(config.config_file_path)))


def on_config(config):
    global _site
    _site = build_site(_root(config))
    # Fill in the Examples entry of the navigation.
    for entry in config.nav or []:
        if isinstance(entry, dict) and "Examples" in entry:
            entry["Examples"] = [f"{EXAMPLES_PAGE_DIR}/index.md"] + [
                {name: page} for name, page in _site.examples
            ]
    return config


def on_files(files, config):
    for page in _site.pages:
        files.append(File.generated(config, page, content=render(_site, page)))
    return files


def on_page_markdown(markdown, page, config, files):
    source = _site.page_source.get(page.file.src_uri) if _site else None
    if source:
        page.edit_url = f"{REPO_URL}/edit/{BRANCH}/{source}"
    return markdown


def on_serve(server, config, builder):
    root = _root(config)
    server.watch(os.path.join(root, "README.md"))
    server.watch(os.path.join(root, EXAMPLES_DIR))
    return server
