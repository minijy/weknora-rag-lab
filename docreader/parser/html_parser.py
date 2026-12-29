"""Static HTML file parser."""

import logging
from collections import Counter
import re

from bs4 import BeautifulSoup
from trafilatura import extract

from docreader.config import CONFIG
from docreader.models.document import Document
from docreader.parser.base_parser import BaseParser
from docreader.parser.chain_parser import PipelineParser
from docreader.parser.markdown_parser import MarkdownParser
from docreader.parser.mhtml_parser import MHTMLParser

logger = logging.getLogger(__name__)

# An uploaded HTML file is converted in full by default, so navigation,
# sidebars and footers are indexed as if they were document body. Setting
# DOCREADER_HTML_MAIN_CONTENT=true indexes only the main content instead, the
# way the URL import path (web_parser.py) already does with trafilatura. It is
# off by default on purpose, so upgrading never changes what a knowledge base
# indexes for documents it already ingests.
#
# Main-content extraction can fail in two ways: the page has no clear article
# body (a form page, a bare link list) or trafilatura misjudges it. Both
# thresholds below keep the full conversion in that case, which is also the
# upstream behavior.
_MIN_EXTRACTED_CHARS = 250
# trafilatura falls back to a plain-text rendering below its own
# MIN_EXTRACTED_SIZE (250); that rendering drops heading levels, tables and
# link targets, so a page that lands between the two thresholds would lose
# structure instead of just losing its chrome. Bracketing at trafilatura's
# own floor keeps the full conversion in charge there.
_MIN_KEEP_RATIO = 0.15
_MARKDOWN_HEADING = re.compile(r"^#{1,6}\s+(.+?)\s*#*\s*$")
_PARAGRAPH_BREAK = re.compile(r"\n[ \t]*\n")


def _restore_retained_section_headings(full: str, extracted: str) -> tuple[str, int]:
    """Restore a direct authored heading only for unique, unchanged prose.

    Source paragraph equality is whitespace-normalized, never paraphrased or
    prefix-matched. Fenced/indented code is not alignment evidence. Do not
    restore removed sections, infer ancestor headings, or re-import page chrome.
    """
    def blocks(markdown: str):
        protected = []
        fence = None
        fence_start = 0
        offset = 0
        for line in markdown.splitlines(keepends=True):
            marker = re.fullmatch(r" {0,3}(`{3,}|~{3,})(.*)", line.rstrip("\r\n"))
            if fence is not None:
                if marker and marker[1][0] == fence[0] and len(marker[1]) >= len(fence) and not marker[2].strip():
                    protected.append((fence_start, offset + len(line)))
                    fence = None
            elif marker and (marker[1][0] != "`" or "`" not in marker[2]):
                fence, fence_start = marker[1], offset
            offset += len(line)
        if fence is not None:
            protected.append((fence_start, len(markdown)))
        result = []
        offset = 0
        boundaries = [(m.start(), m.end()) for m in _PARAGRAPH_BREAK.finditer(markdown)]
        for stop, following in boundaries + [(len(markdown), len(markdown))]:
            raw = markdown[offset:stop]
            text = raw.strip()
            if text:
                start = offset + len(raw) - len(raw.lstrip())
                end = stop - len(raw) + len(raw.rstrip())
                code = bool(re.match(r"(?: {4}|\t)", raw.lstrip("\r\n"))) or any(start < b and end > a for a, b in protected)
                result.append((start, end, text, not code))
            offset = following
        return result

    norm = lambda text: " ".join(text.split())
    source, retained = blocks(full), blocks(extracted)
    source_counts = Counter(norm(b[2]) for b in source if b[3])
    retained_positions = {}
    for i, block in enumerate(retained):
        if block[3]:
            retained_positions.setdefault(norm(block[2]), []).append(i)
    edits = []
    for i in range(1, len(source)):
        heading, paragraph = source[i - 1], source[i]
        if not heading[3] or not paragraph[3] or not _MARKDOWN_HEADING.fullmatch(heading[2]) or _MARKDOWN_HEADING.fullmatch(paragraph[2]):
            continue
        anchor = norm(paragraph[2])
        matches = retained_positions.get(anchor, [])
        if len(anchor) < 24 or source_counts[anchor] != 1 or len(matches) != 1:
            continue
        target_index = matches[0]
        target = retained[target_index]
        previous = retained[target_index - 1] if target_index else None
        expected = _MARKDOWN_HEADING.fullmatch(heading[2])[1].strip().casefold()
        if previous and previous[3]:
            match = _MARKDOWN_HEADING.fullmatch(previous[2])
            label = (match[1] if match else previous[2]).strip().casefold()
            if label == expected:
                if previous[2] != heading[2]:
                    edits.append((previous[0], previous[1], heading[2]))
                continue
        edits.append((target[0], target[0], heading[2] + "\n\n"))
    for start, end, replacement in sorted(edits, reverse=True):
        extracted = extracted[:start] + replacement + extracted[end:]
    return extracted, len(edits)


def extract_main_content(html: str) -> str:
    """Extract the main content of a page with trafilatura.

    Returns the extracted markdown, or an empty string when trafilatura finds
    nothing usable or raises; callers then keep the full conversion.
    """
    try:
        extracted = extract(
            html,
            output_format="markdown",
            include_tables=True,
            include_links=True,
            include_formatting=True,
            # Keep references in Markdown; Go can only resolve/download body
            # images if their URLs survive this extraction step.
            include_images=True,
        )
    except Exception as exc:  # never fail a parse the full conversion can serve
        logger.warning("HTML main-content extraction failed: %s", exc)
        return ""
    return (extracted or "").strip()


def semantic_html_body(soup):
    """Return the unambiguous authored body of a page, when available."""
    landmarks = soup.select('main, [role="main"]')
    if not landmarks and any(header.find_parent("article") is None for header in soup.find_all("header")):
        landmarks = [article for article in soup.find_all("article") if article.find("h1")]
    if len(landmarks) != 1:
        return None
    main = landmarks[0]
    if main.has_attr("hidden") or main.get("aria-hidden") == "true":
        return None

    # A main landmark may contain the documentation site's breadcrumbs or search
    # panel. Remove only regions marked as site chrome before assessing the body.
    chrome = main.select('nav, search, [role~="navigation"], [role~="search"], [role~="contentinfo"]')
    for region in reversed(chrome):
        region.decompose()

    if main.select_one("form, iframe") or len(main.get_text(" ", strip=True)) < _MIN_EXTRACTED_CHARS:
        return None
    return main


class HTMLToMarkdownParser(BaseParser):
    """Convert uploaded HTML bytes to Markdown without browser or network access."""

    def _full_markdown(self, html: str) -> str:
        """Convert the whole page, the way this parser always did."""
        return MHTMLParser(
            file_name=self.file_name,
            file_type=self.file_type,
            extract_images=False,
        ).html_to_markdown(
            html,
            strip_internal_links=False,
            fallback_to_raw_html=False,
        ) or ""

    def parse_into_text(self, content: bytes) -> Document:
        if not content.strip():
            return Document()

        # Inspect the original bytes so BOMs and HTML charset declarations are
        # honored before the shared Markdown conversion runs.
        soup = BeautifulSoup(content, "lxml")
        if soup.find() is None and not soup.get_text(strip=True):
            # A large inline script can leave the primary parser with an empty
            # tree even when the file contains a complete server-rendered body.
            soup = BeautifulSoup(content, "html.parser")
            for script in soup.find_all("script"):
                script.decompose()
        html = soup.decode()

        if CONFIG.html_main_content:
            main = semantic_html_body(soup)
            if main is not None:
                # A publisher-provided main region lets the normal converter
                # preserve the body HTML structure instead of guessing it.
                extracted = self._full_markdown(str(main))
                if len(extracted) >= _MIN_EXTRACTED_CHARS:
                    route = "article_landmark" if main.name == "article" else "main_landmark"
                    return Document(content=extracted, metadata={"html_content_route": route})

        full = self._full_markdown(html)
        if not CONFIG.html_main_content:
            return Document(content=full)

        extracted = extract_main_content(html)
        # Some short articles are repeated by trafilatura's fallback. Do not
        # index extra copies or let them inflate the length/retention guards.
        # Only reject repetitions absent from the full conversion: deliberate
        # repeated paragraphs in the source must remain valid.
        blocks = Counter(line.strip() for line in extracted.splitlines())
        for block, occurrences in blocks.items():
            if occurrences > 1 and len(block) >= 80 and 0 < full.count(block) < occurrences:
                logger.info(
                    "HTML main-content extraction duplicated a body block; keeping the full conversion"
                )
                return Document(content=full)
        if len(extracted) < _MIN_EXTRACTED_CHARS:
            logger.info(
                "HTML main-content extraction returned %d chars (<%d); "
                "keeping the full conversion",
                len(extracted),
                _MIN_EXTRACTED_CHARS,
            )
            return Document(content=full)
        if full and len(extracted) < len(full) * _MIN_KEEP_RATIO:
            logger.info(
                "HTML main-content extraction kept only %d chars of %d; "
                "keeping the full conversion",
                len(extracted),
                len(full),
            )
            return Document(content=full)

        extracted, restored_headings = _restore_retained_section_headings(full, extracted)

        logger.info(
            "HTML main-content extraction applied: kept %d chars, "
            "full conversion would be %d",
            len(extracted),
            len(full),
        )
        metadata = {"html_content_route": "article_extractor"}
        if restored_headings:
            metadata["html_restored_section_headings"] = restored_headings
        return Document(content=extracted, metadata=metadata)


class HTMLParser(PipelineParser):
    """Extract static HTML content and normalize the resulting Markdown."""

    _parser_cls = (HTMLToMarkdownParser, MarkdownParser)
