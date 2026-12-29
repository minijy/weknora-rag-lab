"""PDF parsing with per-page routing between native text and scanned images.

Design (aligned with how MinerU / Docling / DeepDoc route PDFs):

* The dominant signal for "this page is scanned" is the **image-area coverage
  ratio** (image bounding-box area / page area), not the raw character count.
  A scanned page is essentially one big image covering the whole page, even
  when it carries a (often low-quality) embedded OCR text layer. Trusting that
  embedded text layer is what produced garbled RAG content before.
* Pages are classified independently so hybrid PDFs (some native, some scanned)
  are handled correctly. Native pages contribute their text layer; scanned
  pages are rendered to JPEG and tagged ``image_source_type=scanned_pdf`` so the
  Go App can perform OCR/VLM. Optional local OCR transcribes detected scanned
  pages and proposes text from independently located bitmap figures for review.
* A raster-heavy page with substantive painted text contributes both ordered
  native text and an image. Invisible OCR overlays keep the scanned route.

Page routing and the optional local OCR run without an external parsing service.
"""

import base64
from collections import Counter, deque
from contextlib import ExitStack
from ctypes import c_uint
import io
import json
import logging
import os
import re
import statistics
import threading
from decimal import Decimal, ROUND_CEILING
from typing import Iterator

from docreader.config import CONFIG
from docreader.models.document import Document
from docreader.models.parse_manifest import (
    DocumentParseManifest,
    ParseBlock,
    ParseIssue,
    ParseQualityReport,
)
from docreader.parser.base_parser import BaseParser
from docreader.parser.concurrency import parser_worker_limit
from docreader.parser.pdf_figure_evidence import corroborate_package_labels, printed_figure_evidence
from docreader.parser.pdf_map_ranks import map_rank_profile, match_map_ranks
from docreader.parser.pdf_figure_layout import collect_graphics, figure_box, prose_columns
from docreader.parser.pdf_tables import detect_ruled_tables, render_table
from docreader.parser.pdf_business_forms import extract_business_fields, is_business_form_candidate
from docreader.parser.pdf_revision_marks import find_revision_marks
from docreader.parser.source_locator import PageGeometry, page_blocks
from docreader.parser.stream import ParsedDocumentStream, StreamedImage

logger = logging.getLogger(__name__)

# pdfium (the C library behind pypdfium2) is process-global and NOT
# thread-safe: two gRPC worker threads parsing PDFs at the same time corrupt
# its shared state and can deadlock the whole process indefinitely (observed
# as requests stuck in "Parsing document with PDFParser" forever, taking down
# all subsequent uploads too). Every pdfium touch — text extraction, page
# rendering, image extraction — must be serialized behind this single global
# lock. Concurrent PDF uploads are then processed one at a time instead of
# hanging. Non-PDF parsers (docx, xlsx, ...) are unaffected and still run
# concurrently across the gRPC thread pool.
_PDFIUM_LOCK = threading.Lock()


def _restricted_pdf_review(file_name: str, file_type: str, reason: str) -> Document:
    """Return a traceable review when the reader cannot extract the PDF."""
    code, message = {
        "password_required": ("encrypted_pdf", "PDF is password-protected and cannot be parsed without a password"),
        "extraction_prohibited": ("pdf_extraction_prohibited", "PDF permissions prohibit content extraction"),
        "access_unavailable": ("pdf_access_unavailable", "Could not establish content access for this PDF"),
    }[reason]
    issue = ParseIssue(
        code=code,
        message=message,
        retryable=False,
        block_id="pdf-encrypted",
    )
    block = ParseBlock(
        id="pdf-encrypted",
        kind="document",
        start=0,
        end=0,
        status="manual_review",
        route="pdf.decrypt",
        attributes={"reason": reason},
        issues=[issue],
    )
    report = ParseQualityReport(
        status="manual_review",
        completeness=0.0,
        block_count=1,
        completed_blocks=0,
        unresolved_blocks=1,
        counts_by_kind={"document": 1},
        counts_by_status={"manual_review": 1},
        issues=[issue],
    )
    manifest = DocumentParseManifest(
        parser="builtin",
        file_name=file_name,
        file_type=file_type,
        blocks=[block],
        report=report,
    )
    return Document(
        content="",
        metadata={"pdf_encrypted": True},
        parse_manifest=manifest,
    )


def _pdf_access_issue(content: bytes) -> str | None:
    """Check that an encrypted PDF opens normally and permits extraction."""
    from pypdf import PdfReader
    from pypdf.constants import UserAccessPermissions
    import pypdfium2 as pdfium
    import pypdfium2.raw as pdfium_r

    encrypted = False
    try:
        encrypted = PdfReader(io.BytesIO(content), strict=False).is_encrypted
        if not encrypted:
            return None
    except Exception:
        # Let PDFium identify restrictions if the trailer reader rejected the file.
        pass
    try:
        with _PDFIUM_LOCK, pdfium.PdfDocument(content) as document:
            permissions = pdfium_r.FPDF_GetDocUserPermissions(document)
            if not permissions & UserAccessPermissions.EXTRACT:
                return "extraction_prohibited"
    except pdfium.PdfiumError as error:
        if error.err_code == pdfium_r.FPDF_ERR_PASSWORD:
            return "password_required"
        if encrypted or error.err_code == pdfium_r.FPDF_ERR_SECURITY:
            return "access_unavailable"
        # Unreadable input can use the ordinary parser's format error handling.
    return None


def _env_float(name: str, default: float) -> float:
    v = os.environ.get(name)
    if v is None or not str(v).strip():
        return default
    try:
        return float(v)
    except ValueError:
        return default


def _env_int(name: str, default: int) -> int:
    v = os.environ.get(name)
    if v is None or not str(v).strip():
        return default
    try:
        return int(str(v).strip())
    except ValueError:
        return default


def _env_bool(name: str, default: bool) -> bool:
    v = os.environ.get(name)
    if v is None or not str(v).strip():
        return default
    return str(v).strip().lower() in {"1", "true", "yes", "y", "on"}


# A page whose image objects cover at least this fraction of the page area is
# treated as scanned (image-dominated). Native digital pages measure ~0.0-0.05;
# scanned pages measure ~1.0+, so 0.5 leaves a wide safety margin.
SCAN_IMAGE_AREA_RATIO = _env_float("DOCREADER_PDF_SCAN_IMAGE_RATIO", 0.5)
# Below this many characters a page is considered to have no usable text layer.
SCAN_MIN_CHARS_PER_PAGE = _env_int("DOCREADER_PDF_SCAN_MIN_CHARS", 10)
# A near-empty-text page is only rendered as an image if it actually contains
# some image content (avoids rendering genuinely blank pages).
_LOW_TEXT_IMAGE_RATIO = 0.1

# --- Embedded figure extraction (text pages) ------------------------------
# Native pages can embed figures/charts. We surface them as image references so
# the Go App can OCR/caption them (docreader does not caption). Logos, icons,
# watermarks and tiny decorations are filtered out by size, page-area share and
# cross-page repetition.
EXTRACT_EMBEDDED_IMAGES = _env_bool("DOCREADER_PDF_EXTRACT_EMBEDDED_IMAGES", True)
# Minimum pixel width AND height for an embedded image to be kept.
EMBED_MIN_PIXELS = _env_int("DOCREADER_PDF_EMBED_MIN_PIXELS", 80)
# Minimum share of the page area for an embedded image to be kept.
EMBED_MIN_AREA_RATIO = _env_float("DOCREADER_PDF_EMBED_MIN_AREA_RATIO", 0.01)
# An identical image appearing on at least this fraction of text pages is
# treated as a running logo/watermark and dropped.
EMBED_REPEAT_PAGE_FRAC = _env_float("DOCREADER_PDF_EMBED_REPEAT_PAGE_FRAC", 0.5)
# Hard cap on the number of embedded images extracted per document.
EMBED_MAX_IMAGES = _env_int("DOCREADER_PDF_EMBED_MAX_IMAGES", 50)

# --- Layout-aware text extraction (native text pages) ---------------------
# Reconstruct reading order with a geometric XY-cut so multi-column pages are
# linearised column-by-column instead of line-interleaved.
LAYOUT_ORDERING = _env_bool("DOCREADER_PDF_LAYOUT_ORDERING", True)
# When glyphs are positioned without explicit space characters (common in OCR /
# search text layers), insert a space if the horizontal gap exceeds this
# multiple of the line's median glyph width.
WORD_GAP_WIDTH_RATIO = _env_float("DOCREADER_PDF_WORD_GAP_WIDTH_RATIO", 0.4)
# Promote visually larger lines to markdown headings (font-size proxy = rect
# height relative to the page's median line height).
DETECT_HEADINGS = _env_bool("DOCREADER_PDF_DETECT_HEADINGS", True)
# Drop invisible (render-mode 3), off-page and degenerate text — a cheap guard
# against hidden-text prompt injection and OCR artefacts.
FILTER_HIDDEN_TEXT = _env_bool("DOCREADER_PDF_FILTER_HIDDEN_TEXT", True)
# Narrow side strips (arXiv watermarks, page labels) narrower than this share of
# page width are dropped when they look like vertical / single-glyph noise.
MARGIN_COL_WIDTH_RATIO = _env_float("DOCREADER_PDF_MARGIN_COL_WIDTH_RATIO", 0.12)
# Minimum characters on a line before font-size heuristics may promote it to a
# markdown heading (avoids ``### C`` from margin glyphs).
MIN_HEADING_LINE_CHARS = _env_int("DOCREADER_PDF_MIN_HEADING_LINE_CHARS", 8)
# Strip pdfium placeholder glyphs (U+FFFE) and soft hyphens; remove axis/legend text
# from vector figures when a Figure caption is present on the page.
SANITIZE_PDF_TEXT = _env_bool("DOCREADER_PDF_SANITIZE_TEXT", True)
STRIP_CHART_TEXT_DEBRIS = _env_bool("DOCREADER_PDF_STRIP_CHART_DEBRIS", True)
# Render detected vector chart regions (no embedded bitmap) as JPEG for VLM/OCR.
RENDER_VECTOR_FIGURES = _env_bool("DOCREADER_PDF_RENDER_VECTOR_FIGURES", True)
MIN_CHART_REGION_CHARS = _env_int("DOCREADER_PDF_MIN_CHART_REGION_CHARS", 18)
MIN_CHART_REGION_AREA_RATIO = _env_float("DOCREADER_PDF_MIN_CHART_REGION_AREA", 0.015)
MAX_CHART_REGION_AREA_RATIO = _env_float("DOCREADER_PDF_MAX_CHART_REGION_AREA", 0.42)
MAX_FIGURE_HEIGHT_RATIO = _env_float("DOCREADER_PDF_MAX_FIGURE_HEIGHT_RATIO", 0.50)

# --- Force scanned mode ------------------------------------------------------
# When True, ALL PDF pages are rendered as images and routed through OCR/VLM,
# bypassing the automatic text/scanned page classification. Useful for PDFs
# with a low-quality or misleading text layer (web-print, scanned, image-heavy).
# Can be overridden per-upload via parser_engine_overrides.pdf_force_scanned.
FORCE_SCANNED_PDF = _env_bool("DOCREADER_PDF_FORCE_SCANNED", False)
LOCAL_SCANNED_OCR = CONFIG.pdf_local_ocr
LOCAL_FIGURE_OCR_LIMIT = CONFIG.pdf_local_figure_ocr_limit

# --- Source locators ---------------------------------------------------------
# Record where each paragraph of a native text page sits on the page, so a
# citation can open the PDF there and outline the paragraph. Costs one glyph
# pass per text page; disable to only record page numbers.
SOURCE_BOXES = _env_bool("DOCREADER_PDF_SOURCE_BOXES", True)

# pdfium / Adobe text layers often emit U+FFFE for missing hyphenation or ligatures.
_PDF_ARTIFACT_RE = re.compile(r"[\u00ad\u200b-\u200f\ufeff\ufffe\uffff]")
_PDF_ARTIFACT_JOIN_RE = re.compile(r"(\w)[\u00ad\ufffe](\w)")
_CHART_DEBRIS_LINE_RE = re.compile(
    r"^(?:"
    r"[\d\s.]+|"
    r"\d{1,2}|"
    r"\d+-layer|"
    r"iter\.\s*\(1e4\)|"
    r"(?:training|test)\s+error\s*\(%\)"
    r")$",
    re.IGNORECASE,
)
_CHART_LAYER_RE = re.compile(r"^\d+-layer$", re.IGNORECASE)
_FIGURE_CAPTION_RE = re.compile(r"^Figure\s+\d+\b", re.IGNORECASE)
_ARXIV_LINE_RE = re.compile(r"^arXiv:\s*\S+", re.IGNORECASE)
_PAGE_NUM_LINE_RE = re.compile(r"^\d{1,3}$")
_PAGE_CONTEXT_RE = re.compile(
    r"(?:\bpage\b|\bp\.\s*\d+\b|\b\d+\s*(?:of|/)\s*\d+\b)",
    re.IGNORECASE,
)
_CHART_CONTEXT_RE = re.compile(
    r"(?:\bFigure\s+\d+\b|\biter\.\s*\(1e4\)|"
    r"\b(?:training|test)\s+error\b|\b\d+-layer\b)",
    re.IGNORECASE,
)
_NUMERIC_ROW_RE = re.compile(
    r"^(?P<label>[^\d\n]+?)\s+"
    r"(?P<value>[+-]?(?:\d{1,3}(?:,\d{3})+|\d+)(?:\.\d+)?%?)$"
)
_NUMERIC_VALUE_LINE_RE = re.compile(
    r"^[+-]?(?:\d{1,3}(?:,\d{3})+|\d+)(?:\.\d+)?%?$"
)


def _close_pdfium_resource(resource) -> None:
    close = getattr(resource, "close", None)
    if close:
        close()


def _normalize_image_quality(quality: int) -> int:
    return min(95, max(1, quality))


def _classify_page(image_area_ratio: float, text_len: int) -> str:
    """Classify a page as ``"scanned"`` or ``"text"``.

    Image-area coverage is the primary signal; a sparse text layer combined with
    some image content is the secondary signal.
    """
    if image_area_ratio >= SCAN_IMAGE_AREA_RATIO:
        return "scanned"
    if text_len < SCAN_MIN_CHARS_PER_PAGE and image_area_ratio >= _LOW_TEXT_IMAGE_RATIO:
        return "scanned"
    return "text"


def _page_image_area_ratio(page, raw) -> float:
    """Return the fraction of the page area covered by image objects.

    Overlapping images can push the ratio above 1.0; callers only compare it
    against a threshold so that is harmless.
    """
    width, height = page.get_size()
    page_area = float(width) * float(height)
    if page_area <= 0:
        return 0.0

    image_area = 0.0
    for obj in page.get_objects():
        try:
            if obj.type == raw.FPDF_PAGEOBJ_IMAGE:
                left, bottom, right, top = obj.get_bounds()
                image_area += abs((right - left) * (top - bottom))
        except Exception:
            continue
    return image_area / page_area


def _scan_sequence_gaps(pdf, raw, texts, classes, geometries) -> list[int]:
    """Flag a numbered, margin-only page between two scanned pages.

    A printed separator can have this layout too. Keep the page's existing
    route and ask for review rather than inferring absent content.
    """
    def page_labels(text):
        lines = ["".join(line.split()) for line in text.splitlines() if line.strip()]
        numbers = [int(line) for line in lines if re.fullmatch(r"[0-9]{1,5}", line)]
        labels = {line for line in lines if not line.isdecimal()}
        return numbers, labels

    gaps = []
    for i in range(1, len(texts) - 1):
        if classes[i - 1:i + 2] != ["scanned", "text", "scanned"]:
            continue
        numbers, labels = page_labels(texts[i])
        if len(numbers) != 1 or not 2 <= len(labels) <= 4 or sum(map(len, labels)) > 120:
            continue
        before, before_labels = page_labels(texts[i - 1])
        after, after_labels = page_labels(texts[i + 1])
        if before != [numbers[0] - 1] or after != [numbers[0] + 1]:
            continue
        if labels != before_labels or labels != after_labels or geometries.get(i) is None:
            continue
        page = pdf[i]
        try:
            lines = _page_line_boxes(page, raw)
        finally:
            _close_pdfium_resource(page)
        if len(lines) != len(labels) + 1:
            continue
        boxes = [geometries[i].bbox(line["bbox"]) for line in lines]
        if all(box[3] <= 0.20 or box[1] >= 0.80 for box in boxes):
            gaps.append(i + 1)
    return gaps


def _extract_page_text(page) -> str:
    """Plain top-to-bottom text extraction (fallback path)."""
    textpage = None
    try:
        textpage = page.get_textpage()
        return textpage.get_text_range()
    finally:
        _close_pdfium_resource(textpage)


def _sanitize_pdf_text(text: str) -> str:
    """Remove PDF text-layer placeholders and repair broken hyphenations."""
    if not text:
        return text
    text = _PDF_ARTIFACT_RE.sub("", text)
    text = _PDF_ARTIFACT_JOIN_RE.sub(r"\1\2", text)
    return text


def _is_chart_debris_line(line: str) -> bool:
    t = line.strip()
    if not t:
        return False
    if _CHART_DEBRIS_LINE_RE.match(t):
        return True
    if _CHART_LAYER_RE.match(t):
        return True
    # Tick labels like "0 1 2 3 4 5 6 0"
    if re.fullmatch(r"[\d\s.()-]+", t) and len(t) <= 24 and sum(c.isdigit() for c in t) >= 3:
        return True
    return False


def _strip_chart_text_debris(text: str) -> str:
    """Drop runs of axis/legend lines leaked from vector figures into the text layer."""
    if not text:
        return text
    lines = text.replace("\r\n", "\n").replace("\r", "\n").split("\n")
    out: list = []
    i = 0
    while i < len(lines):
        if _is_chart_debris_line(lines[i]):
            j = i
            while j < len(lines) and (
                _is_chart_debris_line(lines[j]) or not lines[j].strip()
            ):
                j += 1
            # Numeric-only lines are also a common representation for table
            # values.  Only remove a run when a nearby chart/figure marker
            # provides positive evidence that it is axis or legend text.
            context_start = max(0, i - 1)
            context_end = min(len(lines), j + 1)
            has_chart_context = any(
                _CHART_CONTEXT_RE.search(lines[k])
                for k in range(context_start, context_end)
            )
            table_context = _tail_looks_like_numeric_table(
                lines[max(0, i - 2) : j]
            )
            if j - i >= 3 and has_chart_context and not table_context:
                i = j
                continue
        out.append(lines[i])
        i += 1
    return "\n".join(out)


def _is_probable_page_num_line(lines: list, index: int) -> bool:
    """Return whether a standalone number is likely a page marker.

    A numeric-only line in the middle of a page is often a table value.  The
    old unconditional filter removed those values, so page-number cleanup is
    deliberately limited to an explicitly labelled edge line or a line adjacent
    to an arXiv header.  Keeping an ambiguous number is safer than silently
    losing document data.
    """
    if index < 0 or index >= len(lines):
        return False
    if not _PAGE_NUM_LINE_RE.fullmatch(lines[index].strip()):
        return False
    nonempty = [i for i, line in enumerate(lines) if line.strip()]
    if not nonempty:
        return False
    pos = nonempty.index(index)
    neighbors = []
    if pos:
        neighbors.append(nonempty[pos - 1])
    if pos + 1 < len(nonempty):
        neighbors.append(nonempty[pos + 1])
    if any(_ARXIV_LINE_RE.match(lines[i].strip()) for i in neighbors):
        return True
    # Keep an edge number unless a nearby line explicitly looks like a page
    # label (``Page 3 of 8`` / ``3 / 8``).  Ambiguous edge numbers can still be
    # legitimate first/last values in a table.
    if index in (nonempty[0], nonempty[-1]):
        return any(_PAGE_CONTEXT_RE.search(lines[i]) for i in neighbors)
    return False


def _strip_arxiv_and_page_num_lines(text: str) -> str:
    lines = text.replace("\r\n", "\n").replace("\r", "\n").split("\n")
    kept: list = []
    for i, ln in enumerate(lines):
        t = ln.strip()
        if _ARXIV_LINE_RE.match(t):
            continue
        if _is_probable_page_num_line(lines, i):
            continue
        if "arXiv:" in ln:
            ln = re.sub(r"\s*arXiv:\s*\S+\s*(?:\[[^\]]+\])?\s*[^\n]*", "", ln).strip()
            if not ln:
                continue
        kept.append(ln)
    return "\n".join(kept)


def _strip_lines_above_figure_captions(text: str) -> str:
    """Remove diagram/chart label lines that sit immediately above a Figure caption."""
    lines = text.replace("\r\n", "\n").replace("\r", "\n").split("\n")
    out: list = []
    for ln in lines:
        if _line_has_figure_caption(ln):
            while out and _is_figure_interior_line(out[-1]):
                # A table can legitimately end immediately before a figure
                # caption.  Preserve a tail with two labelled numeric rows;
                # diagram labels do not have this row-shaped signal.
                if _tail_looks_like_numeric_table(out):
                    break
                out.pop()
            out.append(ln)
        else:
            out.append(ln)
    return "\n".join(out)


def _tail_looks_like_numeric_table(lines: list) -> bool:
    """Detect labelled or alternating label/value rows at the text tail."""
    tail = [line for line in lines[-10:] if line.strip()]
    rows = _structured_numeric_rows("\n".join(tail))
    if rows and rows[-1][0] == len(tail) - 1:
        return True

    numeric = re.compile(
        r"^[+-]?(?:\d{1,3}(?:,\d{3})+|\d+)(?:\.\d+)?%?$"
    )
    for index, header in enumerate(tail[:-2]):
        if (
            header.strip()
            and any(char.isalpha() for char in header)
            and all(numeric.fullmatch(value.strip()) for value in tail[index + 1 :])
        ):
            return True
    pairs = 0
    index = len(tail) - 1
    while index >= 1:
        label = tail[index - 1].strip()
        value = tail[index].strip()
        if (
            label
            and any(char.isalpha() for char in label)
            and len(label) <= 60
            and numeric.fullmatch(value)
        ):
            pairs += 1
            index -= 2
        else:
            break
    return pairs >= 2


def _is_body_paragraph_line(text: str) -> bool:
    t = text.strip()
    if len(t) < 48:
        return False
    return len(t.split()) >= 8


def _is_figure_interior_line(text: str) -> bool:
    """Short, non-body line directly above a Figure caption (diagram labels, ticks)."""
    t = text.strip()
    if not t or _FIGURE_CAPTION_RE.match(t):
        return False
    if _ARXIV_LINE_RE.match(t) or _PAGE_NUM_LINE_RE.match(t):
        return True
    if _is_body_paragraph_line(t):
        return False
    if _is_chart_debris_line(t):
        return True
    # Prose sentence above a figure (wrapped paragraph tail) — keep in text.
    if t.endswith((".", "。", "!", "?", "！")) and len(t) >= 15:
        return False
    if len(t.split()) >= 7:
        return False
    if len(t) <= 40:
        return True
    return False


def _postprocess_pdf_text(text: str) -> str:
    if SANITIZE_PDF_TEXT:
        text = _sanitize_pdf_text(text)
    text = _strip_arxiv_and_page_num_lines(text)
    text = _strip_lines_above_figure_captions(text)
    if STRIP_CHART_TEXT_DEBRIS:
        text = _strip_chart_text_debris(text)
    return text


def _chars_bbox(char_list: list) -> tuple:
    return (
        min(c["x0"] for c in char_list),
        min(c["y0"] for c in char_list),
        max(c["x1"] for c in char_list),
        max(c["y1"] for c in char_list),
    )


def _bbox_area_ratio(bbox, page_w: float, page_h: float) -> float:
    page_area = float(page_w) * float(page_h)
    if page_area <= 0:
        return 0.0
    x0, y0, x1, y1 = bbox
    return max(0.0, (x1 - x0) * (y1 - y0) / page_area)


def _render_page_clip_jpeg(page, bbox, scale: float, quality: int, max_edge: int) -> bytes:
    """Render a PDF page region to JPEG (bbox in PDF points, bottom-left origin)."""
    left, bottom, right, top = bbox
    scale_eff = _effective_scale(page, scale, max_edge)
    bitmap = None
    try:
        bitmap = page.render(scale=scale_eff)
        pil = bitmap.to_pil().convert("RGB")
    finally:
        _close_pdfium_resource(bitmap)
    page_w, page_h = page.get_size()
    x0 = int(left * scale_eff)
    x1 = int(right * scale_eff)
    y0 = int((page_h - top) * scale_eff)
    y1 = int((page_h - bottom) * scale_eff)
    if x1 <= x0 or y1 <= y0:
        raise ValueError("degenerate clip bbox")
    return _pil_to_jpeg_bytes(pil.crop((x0, y0, x1, y1)), quality)


def _pil_to_jpeg_bytes(pil, quality: int) -> bytes:
    buf = io.BytesIO()
    if pil.mode not in ("RGB", "L"):
        pil = pil.convert("RGB")
    pil.save(buf, format="JPEG", quality=quality, optimize=True)
    return buf.getvalue()


def _ocr_embedded_figures(pdf, embedded, scale, quality):
    from docreader.parser.pdf_local_ocr import recognize_figure

    reviews = {}
    attempted = 0
    for index, refs in embedded.items():
        for ref, _, _, box in refs:
            if not box or not (0 <= box[0] < box[2] <= 1 and 0 <= box[1] < box[3] <= 1):
                continue
            if attempted >= LOCAL_FIGURE_OCR_LIMIT:
                reviews[ref] = {"status": "deferred", "reason": "document_figure_ocr_limit"}
                continue
            attempted += 1
            try:
                page = pdf[index]
                try:
                    width, height = page.get_size()
                    x0, y0, x1, y1 = box
                    clip = (x0 * width, (1 - y1) * height, x1 * width, (1 - y0) * height)
                    with parser_worker_limit("pdf_render", CONFIG.pdf_render_max_workers):
                        jpeg = _render_page_clip_jpeg(page, clip, scale, quality, CONFIG.pdf_render_max_edge)
                finally:
                    _close_pdfium_resource(page)
                reviews[ref] = recognize_figure(jpeg, box)
            except Exception:
                logger.warning("Local figure OCR failed on PDF page %d", index + 1, exc_info=True)
                reviews[ref] = {"status": "failed", "reason": "figure_ocr_error"}
    return reviews


def _group_lines_with_chars(chars: list) -> list:
    """Group glyphs into lines; each line includes its char list and bbox."""
    if not chars:
        return []
    heights = [c["y1"] - c["y0"] for c in chars if c["y1"] > c["y0"]]
    med_h = statistics.median(heights) if heights else 1.0
    ordered = sorted(chars, key=lambda c: -(c["y0"] + c["y1"]) / 2)
    groups: list = []
    cur: list = []
    ref = None
    for c in ordered:
        yc = (c["y0"] + c["y1"]) / 2
        if ref is None or abs(yc - ref) <= 0.5 * med_h:
            cur.append(c)
            ref = yc if ref is None else ref
        else:
            groups.append(cur)
            cur = [c]
            ref = yc
    if cur:
        groups.append(cur)

    lines: list = []
    for grp in groups:
        grp_sorted = sorted(grp, key=lambda c: c["x0"])
        text = _join_line_glyphs(grp_sorted)
        if not text:
            continue
        hs = [c["y1"] - c["y0"] for c in grp_sorted if c["y1"] > c["y0"]]
        lines.append(
            {
                "text": text,
                "h": statistics.median(hs) if hs else med_h,
                "chars": grp_sorted,
                "bbox": _chars_bbox(grp_sorted),
            }
        )
    return lines


def _line_has_figure_caption(text: str) -> bool:
    return bool(re.search(r"\bFigure\s+\d+\b", (text or "").strip(), re.IGNORECASE))


_LOCALIZED_FIGURE_CAPTION = re.compile(
    r"^(?:Figure|Fig\.|图)\s*(\d+(?:[-–.]\d+)*)\s*[.:：–—]", re.IGNORECASE
)


def _visible_figure_graphics(page, raw, width, height):
    """Use page-space objects only. Descendants of forms use local coordinates."""
    graphics = []
    frames = []
    for obj in page.get_objects(
        filter=[raw.FPDF_PAGEOBJ_PATH, raw.FPDF_PAGEOBJ_FORM], max_depth=1
    ):
        box = obj.get_bounds()
        x0, y0, x1, y1 = box
        if not (x1 - x0 >= 36 and y1 - y0 >= 28):
            continue
        if x1 - x0 > width * 0.94 or y1 - y0 > height * 0.72:
            continue
        if obj.type == raw.FPDF_PAGEOBJ_FORM:
            # A form containing only text (such as a running head) is not a figure.
            children = raw.FPDFFormObj_CountObjects(obj)
            if not any(
                raw.FPDFPageObj_GetType(raw.FPDFFormObj_GetObject(obj, index))
                in (raw.FPDF_PAGEOBJ_PATH, raw.FPDF_PAGEOBJ_IMAGE)
                for index in range(children)
            ):
                continue
        elif raw.FPDFPath_CountSegments(obj) < 9:
            # A frame can extend a plot's bounds when it encloses actual drawing.
            frames.append(box)
            continue
        graphics.append(box)
    return graphics + [
        frame for frame in frames
        if any(frame[0] - 3 <= x0 and frame[1] - 3 <= y0
               and frame[2] + 3 >= x1 and frame[3] + 3 >= y1
               for x0, y0, x1, y1 in graphics)
    ]


def _localized_figure_bbox(caption, lines, graphics, width, height):
    left, bottom, right, top = caption["bbox"]
    choices = []
    for x0, y0, x1, y1 in graphics:
        gap = y0 - top
        overlap = min(x1, right) - max(x0, left)
        if not (1 <= gap <= 70 and overlap >= min(right - left, x1 - x0) * 0.55):
            continue
        # Include axes outside a plot frame, but stop before text just
        # above the graphic (running heads, section titles and prose).
        padded_left, padded_right = max(0, x0 - 32), min(width, x1 + 12)
        padded_top = min(height, y1 + 10)
        for line in lines:
            lx, ly, rx, _ = line["bbox"]
            if y1 <= ly < padded_top and lx < padded_right and rx > padded_left:
                if any(char.isalpha() for char in line["text"]):
                    padded_top = ly - 1
            if rx <= x0 and rx > padded_left and line["bbox"][3] > y0 and ly < y1:
                if _is_body_paragraph_line(line["text"]):
                    padded_left = rx + 1
        box = (padded_left, max(top + 1, y0 - 30), padded_right, max(y1, padded_top))
        if not (MIN_CHART_REGION_AREA_RATIO <= _bbox_area_ratio(box, width, height)
                <= MAX_CHART_REGION_AREA_RATIO):
            continue
        if box[3] - box[1] > height * MAX_FIGURE_HEIGHT_RATIO:
            continue
        # Axis and legend labels are short. A paragraph or running title
        # within the crop means the graphic cannot safely be isolated.
        x0, y0, x1, y1 = box
        unsafe = any(
            min(x1, line["bbox"][2]) - max(x0, line["bbox"][0]) >=
            min(16, (line["bbox"][2] - line["bbox"][0]) * 0.5)
            and line["bbox"][3] > y0 and line["bbox"][1] < y1
            and (_LOCALIZED_FIGURE_CAPTION.match(line["text"])
                 or _is_body_paragraph_line(line["text"])
                 and sum(char.isalpha() for char in line["text"]) >= 25)
            for line in lines
        )
        if not unsafe:
            choices.append((box, gap))
    if not choices:
        return None
    nearest = min(gap for _, gap in choices)
    return max(
        (box for box, gap in choices if gap <= nearest + 24),
        key=lambda box: _bbox_area_ratio(box, width, height),
    )


def _inject_figure_markdown_before_captions(text: str, clips: list) -> str:
    """Match clips to caption numbers without breaking a Markdown table."""
    if not clips:
        return text
    lines = text.replace("\r\n", "\n").replace("\r", "\n").split("\n")
    by_number = {}
    for ref_path, _data, _y, caption, _bbox in clips:
        match = _LOCALIZED_FIGURE_CAPTION.match(caption)
        if match:
            by_number[match[1]] = ref_path

    placed = set()
    for i, ln in enumerate(lines):
        caption = ln.strip().lstrip("#").strip()
        match = _LOCALIZED_FIGURE_CAPTION.match(caption)
        if not match:
            continue
        ref_path = by_number.get(match[1])
        if ref_path and ref_path not in placed:
            lines[i] = f"![{os.path.basename(ref_path)}]({ref_path})\n\n{ln}"
            placed.add(ref_path)
    for ref_path, *_ in clips:
        if ref_path not in placed:
            lines.extend(("", f"![{os.path.basename(ref_path)}]({ref_path})"))
            placed.add(ref_path)
    return "\n".join(lines)


def _extract_vector_figure_clips(
    page,
    page_index: int,
    plain_text: str,
    raw,
    base_name: str,
    scale: float,
    quality: int,
    max_edge: int,
    figure_evidence: dict | None = None,
    rank_profile: dict | None = None,
) -> list:
    """Render a captioned region only when a graphic anchors the crop."""
    if not RENDER_VECTOR_FIGURES or not re.search(r"(?:Figure|Fig\.|图)\s*\d", plain_text, re.I):
        return []
    geometry = _page_geometry(page)
    if geometry is None or geometry.rotation or geometry.left or geometry.bottom:
        return []
    textpage = None
    try:
        textpage = page.get_textpage()
        chars, width = _page_chars(textpage, page, raw)
        height = geometry.height
        lines = [
            segment
            for line in _group_lines_with_chars(chars)
            for segment in _split_line_at_gaps(line)
        ]
        text_runs = _native_stream_lines(chars, statistics.median(
            c["y1"] - c["y0"] for c in chars if c["y1"] > c["y0"]
        ))
        captions = []
        for line in [*text_runs, *lines]:
            match = _LOCALIZED_FIGURE_CAPTION.match(line["text"])
            if not match:
                continue
            if re.search(r"\bFigure\s+\d+(?:-\d+)*\s*[.:]", line["text"][match.end():], re.I):
                continue
            prior = next((i for i, saved in enumerate(captions)
                          if _LOCALIZED_FIGURE_CAPTION.match(saved["text"])[1] == match[1]
                          and abs(saved["bbox"][1] - line["bbox"][1]) <= 4), None)
            if prior is None:
                captions.append(line)
            elif len(line["text"]) > len(captions[prior]["text"]):
                captions[prior] = line
        if not captions:
            return []
        captions.sort(key=lambda line: (-round(line["bbox"][1] / 7), line["bbox"][0]))
        graphics = _visible_figure_graphics(page, raw, width, height)
        layout_graphics = collect_graphics(page, raw, width, height)
        prose = prose_columns(text_runs)
        results = []
        used = set()
        for caption in captions:
            # Use stream fragments as the prose veto so nearby columns and
            # chart labels do not become one artificial paragraph.
            layout = figure_box(caption, captions, layout_graphics, text_runs, prose, width, height)
            bbox = layout if layout else _localized_figure_bbox(
                caption, text_runs, graphics, width, height
            )
            if bbox is None or bbox in used:
                continue
            used.add(bbox)
            jpeg = _render_page_clip_jpeg(page, bbox, scale, quality, max_edge)
            ref_path = f"images/{base_name}_p{page_index + 1}_fig{len(results) + 1}.jpg"
            if figure_evidence is not None:
                x0, y0, x1, y1 = bbox
                in_crop = [
                    glyph for glyph in chars
                    if x0 <= (glyph["x0"] + glyph["x1"]) / 2 <= x1
                    and y0 <= (glyph["y0"] + glyph["y1"]) / 2 <= y1
                ]
                label_runs = _native_stream_lines(in_crop, 8)
                if evidence := printed_figure_evidence(caption["text"], [line["text"] for line in label_runs]):
                    if rank_profile and evidence["kind"] == "rank_map":
                        match_map_ranks(page, raw, page_index + 1, caption["text"], bbox,
                                        label_runs, geometry, rank_profile, evidence)
                    figure_evidence[ref_path] = evidence
            results.append((ref_path, base64.b64encode(jpeg).decode("ascii"),
                            bbox[3], caption["text"], geometry.bbox(bbox)))
        return results
    except Exception:
        logger.debug("vector figure clip failed on page %d", page_index, exc_info=True)
        return []
    finally:
        _close_pdfium_resource(textpage)


def _collect_invisible_boxes(page, raw) -> list:
    """Bounding boxes of invisible (render-mode 3) text objects on the page."""
    boxes: list = []
    try:
        for obj in page.get_objects():
            if obj.type != raw.FPDF_PAGEOBJ_TEXT:
                continue
            try:
                mode = raw.FPDFTextObj_GetTextRenderMode(obj.raw)
            except Exception:
                continue
            if mode != raw.FPDF_TEXTRENDERMODE_INVISIBLE:
                continue
            try:
                left, bottom, right, top = obj.get_bounds()
            except Exception:
                continue
            boxes.append(
                (min(left, right), min(bottom, top), max(left, right), max(bottom, top))
            )
    except Exception:
        return []
    return boxes


def _point_in_boxes(x: float, y: float, boxes: list) -> bool:
    for x0, y0, x1, y1 in boxes:
        if x0 <= x <= x1 and y0 <= y <= y1:
            return True
    return False


def _page_chars(textpage, page, raw, *, return_filter_info: bool = False) -> tuple:
    """Return ``(chars, page_width)`` with hidden/off-page glyphs filtered.

    Working at the glyph level (instead of pdfium rect segments) keeps mixed
    CJK + Latin/number lines in their true left-to-right order, which the
    rect-level ``get_text_bounded`` API scrambles. Each glyph keeps its tight
    horizontal extent (the ink box, used for bounding and filtering) and the
    horizontal extent of the loose box (the advance box, used for word-gap
    inference), while its vertical extent comes from the loose box, which
    spans the font's ascent to descent, so every glyph of a line shares one
    height and lines do not split by letter shape.

    When ``return_filter_info`` is true, a third value reports whether any
    source glyph was intentionally filtered as hidden or off-page. Callers
    can then avoid falling back to the unfiltered plain text when a PDF
    contains hidden or off-page text.
    """
    n = textpage.count_chars()
    if n <= 0:
        return ([], 0.0, False) if return_filter_info else ([], 0.0)
    # Glyph coordinates are unrotated PDF user space. get_size() reports
    # rotated dimensions and would discard valid text on cropped/rotated pages.
    try:
        crop_left, crop_bottom, crop_right, crop_top = page.get_cropbox()
        # Some converters write reversed corners. Compare glyphs against the
        # normalized bounds, as PageGeometry does for source locators.
        crop_left, crop_right = min(crop_left, crop_right), max(crop_left, crop_right)
        crop_bottom, crop_top = min(crop_bottom, crop_top), max(crop_bottom, crop_top)
    except Exception:
        width, height = page.get_size()
        crop_left, crop_bottom, crop_right, crop_top = 0, 0, width, height
    width = crop_right - crop_left
    invisible = _collect_invisible_boxes(page, raw) if FILTER_HIDDEN_TEXT else []

    chars: list = []
    source_count = 0
    filtered_count = 0
    for i in range(n):
        try:
            left, _, right, _ = textpage.get_charbox(i)
            try:
                adv_left, bottom, adv_right, top = textpage.get_charbox(i, loose=True)
            except TypeError:
                # Keep compatibility with the small PDFium test doubles and
                # older pypdfium2 releases that do not expose ``loose``.
                adv_left, bottom, adv_right, top = textpage.get_charbox(i)
        except Exception:
            source_count += 1
            continue
        ch = textpage.get_text_range(i, 1)
        if ch in ("\r", "\n"):
            continue
        source_count += 1
        x0, x1 = (left, right) if left <= right else (right, left)
        y0, y1 = (bottom, top) if bottom <= top else (top, bottom)
        ax0, ax1 = (adv_left, adv_right) if adv_left <= adv_right else (adv_right, adv_left)
        if FILTER_HIDDEN_TEXT:
            if x1 < crop_left or x0 > crop_right or y1 < crop_bottom or y0 > crop_top:
                filtered_count += 1
                continue  # off-page glyph
            if invisible and _point_in_boxes((x0 + x1) / 2, (y0 + y1) / 2, invisible):
                filtered_count += 1
                continue  # covered by an invisible text object
        chars.append({
            "x0": x0, "y0": y0, "x1": x1, "y1": y1,
            "ax0": ax0, "ax1": ax1,
            "ch": ch, "i": i,
        })
    if return_filter_info:
        return chars, width, filtered_count > 0
    return chars, width


def _page_has_invisible_text(page, raw) -> bool:
    """Whether ``page`` contains text objects hidden from normal rendering."""
    if not FILTER_HIDDEN_TEXT:
        return False
    try:
        return bool(_collect_invisible_boxes(page, raw))
    except Exception:
        # A failed probe should not change the existing plain-text route.  The
        # full glyph-level probe still runs whenever layout extraction is used.
        return False


def _page_has_filtered_text(page, raw) -> bool:
    """Whether layout filtering would discard hidden or off-page glyphs."""
    if not FILTER_HIDDEN_TEXT:
        return False
    if _page_has_invisible_text(page, raw):
        return True
    textpage = None
    try:
        textpage = page.get_textpage()
        _, _, filtered = _page_chars(textpage, page, raw, return_filter_info=True)
        return filtered
    except Exception:
        return False
    finally:
        _close_pdfium_resource(textpage)


def _find_split(items: list, axis: str, min_gap: float):
    """Return a coordinate at the widest clean gap on ``axis`` ('x'), or None.

    A "clean" gap means no item interval bridges it — i.e. a full-height column
    gutter. Used to detect multi-column layouts.
    """
    lo, hi = ("x0", "x1") if axis == "x" else ("y0", "y1")
    intervals = sorted(((s[lo], s[hi]) for s in items), key=lambda iv: iv[0])
    cur_end = intervals[0][1]
    best_gap, best_cut = 0.0, None
    for a, b in intervals[1:]:
        gap = a - cur_end
        if gap >= min_gap and gap > best_gap:
            best_gap, best_cut = gap, cur_end + gap / 2
        if b > cur_end:
            cur_end = b
    return best_cut


def _split_columns(chars: list, scale: float, width: float, depth: int = 0) -> list:
    """Split glyphs into reading-order columns at full-height gutters."""
    if len(chars) <= 1 or depth > 10:
        return [chars]
    min_gap = max(scale * 2.5, width * 0.04)
    cut = _find_split(chars, "x", min_gap)
    if cut is None:
        return [chars]
    left = [c for c in chars if (c["x0"] + c["x1"]) / 2 < cut]
    right = [c for c in chars if (c["x0"] + c["x1"]) / 2 >= cut]
    if not left or not right:
        return [chars]
    return _split_columns(left, scale, width, depth + 1) + _split_columns(
        right, scale, width, depth + 1
    )


def _column_x_span(chars: list) -> float:
    if not chars:
        return 0.0
    return max(c["x1"] for c in chars) - min(c["x0"] for c in chars)


def _column_single_line_fraction(lines: list) -> float:
    if not lines:
        return 0.0
    single = sum(1 for ln in lines if len(ln["text"]) <= 2)
    return single / len(lines)


def _is_artifact_column(chars: list, width: float) -> bool:
    """Detect margin strips and vertical watermarks (e.g. arXiv sidebar).

    Docling / MinerU solve this with learned layout regions; here we use
    geometry only: a narrow column whose lines are mostly one glyph tall is not
    part of the reading order.
    """
    if not chars or width <= 0:
        return True
    span = _column_x_span(chars)
    if span <= 0:
        return True
    lines = _group_lines(chars)
    single_frac = _column_single_line_fraction(lines)
    narrow = span / width < MARGIN_COL_WIDTH_RATIO
    if narrow and single_frac >= 0.45:
        return True
    ys = [(c["y0"] + c["y1"]) / 2 for c in chars]
    y_span = max(ys) - min(ys)
    # Vertical text: tall stack, narrow horizontal extent, mostly one char/line.
    if y_span > span * 3.5 and len(chars) >= 8 and single_frac >= 0.35:
        return True
    return False


def _filter_reading_columns(chars: list, scale: float, width: float) -> list:
    """Split into columns and drop margin / watermark strips."""
    cols = _split_columns(chars, scale, width)
    table_pair = _find_numeric_table_columns(chars, scale, width, cols)
    if table_pair is not None:
        # Keep aligned table cells in one visual stream so rows such as
        # ``Aster 124`` are not emitted as a label block followed by a value
        # block, while still dropping unrelated margin/artifact columns.
        # ``chars`` has already passed hidden/off-page filtering.
        value_col, label_col = table_pair
        table_cols = [
            c
            for c in cols
            if not _is_artifact_column(c, width) or c is value_col or c is label_col
        ]
        if table_cols:
            return [[char for column in table_cols for char in column]]
        return [chars]
    kept = [c for c in cols if not _is_artifact_column(c, width)]
    if kept:
        return kept
    # All columns looked like noise — keep the widest glyph set (main body).
    if len(cols) > 1:
        return [max(cols, key=_column_x_span)]
    return cols


def _is_numeric_value_line(text: str) -> bool:
    t = (text or "").strip()
    return bool(
        _NUMERIC_VALUE_LINE_RE.fullmatch(t)
        or (
            re.fullmatch(r"[\d\s./()%+-]+", t)
            and any(char.isdigit() for char in t)
        )
    )


def _looks_like_numeric_table_columns(
    chars: list, scale: float, width: float, columns: list | None = None
) -> bool:
    """Identify a narrow, aligned value column before artifact filtering.

    A real two-column page should remain column-wise.  A simple table often
    looks different: one narrow column contains a header and mostly numeric
    values, and its baselines line up with labels in a wider column.  This
    signal lets the caller choose the plain extractor only for that table-like
    shape instead of turning every numeric mismatch into a page-wide fallback.
    """
    return _find_numeric_table_columns(chars, scale, width, columns) is not None


def _find_numeric_table_columns(
    chars: list, scale: float, width: float, columns: list | None = None
) -> tuple[list, list] | None:
    """Return the aligned value/label columns when a numeric table is found."""
    if not chars or width <= 0:
        return None
    cols = columns if columns is not None else _split_columns(chars, scale, width)
    if len(cols) < 2:
        return None

    for value_col in cols:
        span_ratio = _column_x_span(value_col) / width
        if span_ratio > 0.22:
            continue
        value_lines = _group_lines_with_chars(value_col)
        if len(value_lines) < 2:
            continue
        numeric_lines = [
            line for line in value_lines if _is_numeric_value_line(line["text"])
        ]
        if not numeric_lines or len(numeric_lines) / len(value_lines) < 0.4:
            continue
        # Require a textual header/label in the narrow column.  This keeps a
        # vertical numeric watermark from being mistaken for a table.
        text_lines = [
            line
            for line in value_lines
            if not _is_numeric_value_line(line["text"])
            and any(char.isalpha() for char in line["text"])
        ]
        if not text_lines:
            continue

        value_ys = [
            (line["bbox"][1] + line["bbox"][3]) / 2 for line in numeric_lines
        ]
        for label_col in cols:
            if label_col is value_col:
                continue
            label_lines = _group_lines_with_chars(label_col)
            label_ys = [
                (line["bbox"][1] + line["bbox"][3]) / 2
                for line in label_lines
            ]
            label_text_ys = [
                (line["bbox"][1] + line["bbox"][3]) / 2
                for line in label_lines
                if any(char.isalpha() for char in line["text"])
            ]
            tolerance = max(scale * 0.75, 2.0)
            header_ys = [
                (line["bbox"][1] + line["bbox"][3]) / 2 for line in text_lines
            ]
            header_aligned = any(
                abs(y - other_y) <= tolerance
                for y in header_ys
                for other_y in label_text_ys
            )
            if not header_aligned:
                continue
            aligned = sum(
                any(abs(y - other_y) <= tolerance for other_y in label_ys)
                for y in value_ys
            )
            # A table may contain an empty value cell. In that case the one
            # remaining numeric row still carries enough evidence when its
            # header and the label column share the same baseline.
            required_alignment = (
                1 if len(value_ys) == 1 else max(2, (len(value_ys) + 1) // 2)
            )
            if aligned >= required_alignment:
                return value_col, label_col
    return None


def _merge_orphan_punctuation_lines(lines: list) -> list:
    """Attach lines that are only punctuation to the previous visual line.

    Many PDFs place ``.`` in figure labels or footnotes on a slightly different
    baseline; grouping by y then leaves ``Figure 1`` and ``2:`` on separate lines.
    """
    if not lines:
        return []
    merged: list = []
    for ln in lines:
        t = ln["text"].strip()
        if (
            merged
            and t
            and len(t) <= 4
            and all(c in ".,;:!?…·" or c.isspace() for c in t)
        ):
            suffix = "".join(t.split())
            prev = merged[-1]["text"]
            if suffix and prev and not prev.endswith((" ", "-")):
                merged[-1]["text"] = prev + suffix
            else:
                merged[-1]["text"] = (prev + " " + t).strip()
            continue
        merged.append(dict(ln))
    return merged


def _advance_extent(glyph: dict) -> tuple:
    """Return the glyph's advance box, falling back to its ink box.

    Word gaps must be measured on the advance box. Ink is narrower than the
    advance for narrow glyphs ('I', 'l', 'i', '1', ':'), so measuring ink
    leaves a phantom gap before the next glyph — enough to split "report ID"
    into "report I D" once the gap passes the threshold. Advance boxes tile a
    line exactly, so an intra-word gap is 0 and only a real space is positive.
    Callers that build glyphs without an advance box keep the ink measurement.
    """
    return glyph.get("ax0", glyph["x0"]), glyph.get("ax1", glyph["x1"])


def _join_line_glyphs(ln_sorted: list) -> str:
    """Join a visual line's glyphs, inferring word spaces from horizontal gaps."""
    if not ln_sorted:
        return ""
    widths = [
        right - left
        for left, right in (_advance_extent(c) for c in ln_sorted)
        if right > left
    ]
    med_w = statistics.median(widths) if widths else 1.0
    gap_threshold = med_w * WORD_GAP_WIDTH_RATIO

    parts: list[str] = []
    for i, cur in enumerate(ln_sorted):
        ch = cur["ch"]
        if i == 0:
            parts.append(ch)
            continue
        prev = ln_sorted[i - 1]
        if ch.isspace() or prev["ch"].isspace():
            if not ch.isspace() or (parts and not parts[-1].endswith(" ")):
                parts.append(ch)
            continue
        prev_right = _advance_extent(prev)[1]
        gap = _advance_extent(cur)[0] - prev_right
        # PDF producers frequently position digits with a small kerning gap,
        # especially in right-aligned table cells.  Treating that gap as a
        # word boundary turns ``124`` into ``1 24``.  Keep the normal gap
        # heuristic for genuinely separated numeric cells (larger gaps).
        numeric_pair = (
            prev["ch"] in "0123456789.,%+-"
            and ch in "0123456789.,%+-"
            and (prev["ch"].isdigit() or ch.isdigit())
        )
        if gap > gap_threshold and not (
            numeric_pair and gap <= med_w * 1.25
        ):
            parts.append(" ")
        parts.append(ch)
    return "".join(parts).strip()


def _group_lines(chars: list) -> list:
    """Group a column's glyphs into lines (top-to-bottom, glyphs sorted by x)."""
    if not chars:
        return []
    heights = [c["y1"] - c["y0"] for c in chars if c["y1"] - c["y0"] > 0]
    med_h = statistics.median(heights) if heights else 1.0

    ordered = sorted(chars, key=lambda c: -(c["y0"] + c["y1"]) / 2)
    lines: list = []
    cur: list = []
    ref = None
    for c in ordered:
        yc = (c["y0"] + c["y1"]) / 2
        if ref is None or abs(yc - ref) <= 0.5 * med_h:
            cur.append(c)
            ref = yc if ref is None else ref
        else:
            lines.append(cur)
            cur = [c]
            ref = yc
    if cur:
        lines.append(cur)

    out: list = []
    for ln in lines:
        ln_sorted = sorted(ln, key=lambda c: c["x0"])
        text = _join_line_glyphs(ln_sorted)
        if not text:
            continue
        hs = [c["y1"] - c["y0"] for c in ln_sorted if c["y1"] - c["y0"] > 0]
        out.append({"h": statistics.median(hs) if hs else med_h, "text": text})
    return out


def _segments_to_markdown(lines: list) -> str:
    """Render merged lines to text, promoting visually large lines to headings."""
    if not lines:
        return ""
    body = statistics.median([ln["h"] for ln in lines])

    def level(ln) -> int:
        txt = ln["text"]
        if (
            not DETECT_HEADINGS
            or body <= 0
            or len(txt) > 80
            or len(txt) < MIN_HEADING_LINE_CHARS
        ):
            return 0
        if txt[-1:] in ".。!！?？,，;；:：":
            return 0
        r = ln["h"] / body
        if r >= 2.0:
            return 1
        if r >= 1.6:
            return 2
        if r >= 1.35:
            return 3
        return 0

    levels = [level(ln) for ln in lines]
    # If too many lines qualify, the font sizes are too uniform/noisy to trust.
    if sum(1 for x in levels if x) > max(1, int(0.4 * len(lines))):
        levels = [0] * len(lines)

    out = []
    for ln, lv in zip(lines, levels):
        out.append(("#" * lv + " " + ln["text"]) if lv else ln["text"])
    return "\n".join(out)


def _chars_to_layout_markdown(chars: list, scale: float, width: float) -> str:
    blocks: list = []
    for col in _filter_reading_columns(chars, scale, width):
        lines = _merge_orphan_punctuation_lines(_group_lines(col))
        md = _segments_to_markdown(lines)
        if md:
            blocks.append(md)
    return "\n".join(blocks)


def _ruled_table_page(page, raw, detector_page, geometry):
    if geometry is None or geometry.rotation or geometry.left or geometry.bottom:
        return None
    expected = (0, 0, geometry.width, geometry.height)
    if any(abs(actual - wanted) > 0.1 for actual, wanted in zip(detector_page.bbox, expected)):
        return None
    candidates = detect_ruled_tables(detector_page)
    if not candidates:
        return None
    textpage = page.get_textpage()
    try:
        chars, width = _page_chars(textpage, page, raw)
    finally:
        _close_pdfium_resource(textpage)
    if not chars:
        return None

    def cell_text(glyphs):
        return " ".join(line["text"] for line in _group_lines_with_chars(glyphs))

    heights = [c["y1"] - c["y0"] for c in chars if c["y1"] > c["y0"]]
    scale = (statistics.median(heights) if heights else 1.0) or 1.0
    parts, row_locators = [], []
    end_of_previous_band = geometry.height + 1
    for candidate in candidates:
        rows, (left, bottom, right, top) = render_table(
            candidate, geometry.height, chars, cell_text,
            lambda glyphs: [(line["text"], line["bbox"]) for line in _group_lines_with_chars(glyphs)],
        )
        if not rows or top > end_of_previous_band:
            return None
        above, beside = [], []
        for glyph in chars:
            y = (glyph["y0"] + glyph["y1"]) / 2
            x = (glyph["x0"] + glyph["x1"]) / 2
            if top <= y < end_of_previous_band:
                above.append(glyph)
            elif bottom <= y < top and not left <= x < right and glyph["ch"].strip():
                beside.append(glyph)
        # A side-by-side text column cannot be read by the vertical-band
        # assembler. Preserve the original extraction for that page.
        if beside:
            return None
        parts.append(_postprocess_pdf_text(_chars_to_layout_markdown(above, scale, width)).strip())
        parts.append("\n".join(row.text for row in rows))
        row_locators.extend((row.text, geometry.bbox(row.bbox)) for row in rows if row.bbox)
        end_of_previous_band = bottom
    below = [g for g in chars if (g["y0"] + g["y1"]) / 2 < end_of_previous_band]
    parts.append(_postprocess_pdf_text(_chars_to_layout_markdown(below, scale, width)).strip())
    return "\n\n".join(part for part in parts if part), row_locators, len(candidates)


def _layout_line_stats(text: str) -> tuple:
    """Return (line_count, single_char_line_count, punct_only_line_count)."""
    lines = [ln.strip() for ln in text.splitlines() if ln.strip()]
    if not lines:
        return 0, 0, 0
    single = sum(1 for ln in lines if len(ln) <= 2)
    punct_only = sum(
        1
        for ln in lines
        if len(ln) <= 4 and re.fullmatch(r"[\s.,;:!?…·\-–—]+", ln)
    )
    return len(lines), single, punct_only


def _layout_garbled_line_fraction(text: str) -> float:
    """Share of lines that look like broken OCR (many 1–2 letter tokens)."""
    lines = [ln.strip() for ln in text.splitlines() if ln.strip()]
    if not lines:
        return 0.0
    garbled = 0
    for ln in lines:
        words = ln.split()
        if len(words) >= 6 and sum(1 for w in words if len(w) <= 2) / len(words) > 0.45:
            garbled += 1
    return garbled / len(lines)


def _numeric_row_values(text: str) -> list:
    """Return compact ``(line_index, label, value)`` rows from plain text.

    This is intentionally conservative: a row must end in one numeric value,
    have a short non-numeric label, and contain at least one letter.  It is a
    signal for choosing between extraction paths, not a table parser.
    """
    rows: list = []
    for index, line in enumerate((text or "").splitlines()):
        match = _NUMERIC_ROW_RE.fullmatch(line.strip())
        if not match:
            continue
        label = match.group("label").strip()
        if (
            not label
            or len(label) > 60
            or len(label.split()) > 4
            or label[-1:] in ".,;:!?"
            or not any(char.isalpha() for char in label)
        ):
            continue
        rows.append((index, label, match.group("value")))
    return rows


def _structured_numeric_rows(text: str) -> list:
    """Return numeric rows only when at least two occur near each other."""
    rows = _numeric_row_values(text)
    if len(rows) < 2:
        return []
    for first, second in zip(rows, rows[1:]):
        if second[0] - first[0] <= 3:
            return rows
    return []


def _normalized_numeric_value(value: str) -> str:
    return value.replace(",", "").lower()


def _preserves_source_words(plain: str, layout: str) -> bool:
    # Geometry may reorder words, never replace a source word by fragments.
    # Compare word counts, independent of vocabulary and language; punctuation
    # and page numbering are handled by their existing extraction rules.
    words = lambda value: Counter(re.findall(r"\b[^\W\d_]+\b", value))
    digits = lambda value: Counter(ch for ch in value if ch.isdecimal())
    return not (words(plain) - words(layout)) and digits(plain) == digits(layout)


def _has_displaced_inline_runs(page, raw) -> bool:
    """Detect source-stream inversions within a visual line, independent of words.

    Separately painted emphasis can be appended after a paragraph in the PDF
    stream. A fluent-looking plain extraction is then semantically unsafe.
    Only inspect LTR alphabetic lines; RTL and numeric tables stay on their
    existing route. Do not infer or insert missing words.
    """
    textpage = None
    try:
        textpage = page.get_textpage()
        chars, _ = _page_chars(textpage, page, raw)
        for line in _group_lines_with_chars(chars):
            glyphs = [c for c in line["chars"] if c["ch"].isalpha()]
            if len(glyphs) < 8:
                continue
            import unicodedata
            if any(unicodedata.bidirectional(c["ch"]) in ("R", "AL") for c in glyphs):
                continue
            for left, right in zip(glyphs, glyphs[1:]):
                if left.get("i", 0) > right.get("i", 0) + 2:
                    return True
        return False
    except Exception:
        logger.debug("inline stream check unavailable", exc_info=True)
        return False
    finally:
        _close_pdfium_resource(textpage)


def _plain_is_well_formed(plain: str) -> bool:
    """True when pdfium plain text already has usable words and punctuation.

    Academic PDFs (arXiv) and TOCs already expose a good text layer; running
    geometric layout on them often destroys citations and words. Scanned books
    with a poor text layer (no commas in refs, short glued tokens) still need
    layout gap inference.
    """
    plain = (plain or "").strip()
    if not plain:
        return False
    if re.search(r"\[\w+,\s", plain):
        return True
    if plain.count(" . . ") >= 2:
        return True
    words = re.findall(r"\S+", plain)
    if len(words) < 30:
        return False
    avg_len = sum(len(w) for w in words) / len(words)
    return avg_len >= 5.0


def _should_prefer_plain(
    plain: str, layout: str, *, allow_structured_rows: bool = True
) -> bool:
    """Fall back to pdfium plain text when layout reconstruction looks broken.

    ``allow_structured_rows`` is disabled by the page router unless geometry
    identifies a narrow, aligned numeric table column.  This prevents a real
    two-column page from being replaced by its potentially interleaved plain
    stream merely because it contains numbers.
    """
    layout = (layout or "").strip()
    plain = (plain or "").strip()
    if not layout:
        return True
    if not plain:
        return False

    # Geometry must never change numeric evidence (1.5 -> 1 5, -5 -> 5).
    # Compare a multiset so legitimate column reordering is still allowed.
    numbers = re.compile(r"[+−-]?\d+(?:[.,:/]\d+)*(?:[%‰])?")
    if Counter(numbers.findall(plain)) != Counter(numbers.findall(layout)):
        return True

    # A geometric split is useful for glued prose, but it can turn a simple
    # table into one column of labels and another column of values.  When the
    # plain extractor exposes adjacent labelled numeric rows and the layout
    # loses one of those values as an intact row, retain the plain version so
    # the item/value correspondence survives.
    plain_rows = _structured_numeric_rows(plain) if allow_structured_rows else []
    if plain_rows:
        layout_rows = _structured_numeric_rows(layout)
        plain_values = Counter(_normalized_numeric_value(row[2]) for row in plain_rows)
        layout_values = Counter(_normalized_numeric_value(row[2]) for row in layout_rows)
        missing_values = sum((plain_values - layout_values).values())
        if missing_values:
            return True
        if not missing_values and len(plain_rows) >= len(layout_rows):
            # Both paths retained the values, but the plain stream keeps the
            # table rows together with surrounding headings and prose.  Prefer
            # it when it is at least as structurally complete.
            return True

    n, single, punct_only = _layout_line_stats(layout)
    if n == 0:
        return True
    if single / n >= 0.18 or punct_only / n >= 0.12:
        return True
    garbled = _layout_garbled_line_fraction(layout)
    if garbled >= 0.20 and _layout_garbled_line_fraction(plain) < 0.08:
        return True
    if re.search(r"\[\w+,\s", plain) and re.search(
        r"\[\w+\s+\w+\s+\d", layout
    ):
        return True
    # Title / lead sentence from plain should survive in layout.
    for ln in plain.splitlines():
        probe = ln.strip()
        if len(probe) < 24:
            continue
        alnum = "".join(c for c in probe if c.isalnum())[:16]
        if len(alnum) < 12:
            continue
        layout_alnum = "".join(c for c in layout if c.isalnum())
        if alnum not in layout_alnum:
            return True
        break
    return False


def _extract_layout_text(page, raw, *, return_metadata: bool = False):
    """Layout-aware extraction: reading order + headings + hidden-text filter.

    Falls back to plain extraction on any failure so a single odd page never
    breaks the document.
    """
    textpage = None
    filtered = False
    table_hint = False
    try:
        textpage = page.get_textpage()
        chars, width, filtered = _page_chars(
            textpage, page, raw, return_filter_info=True
        )
        if not chars:
            result = ""
        else:
            heights = [
                c["y1"] - c["y0"] for c in chars if c["y1"] - c["y0"] > 0
            ]
            scale = (statistics.median(heights) if heights else 1.0) or 1.0
            table_hint = _looks_like_numeric_table_columns(chars, scale, width)
            result = _chars_to_layout_markdown(chars, scale, width)
    except Exception:
        logger.debug("layout extraction failed; using plain text", exc_info=True)
        result = _extract_page_text(page)
    finally:
        _close_pdfium_resource(textpage)
    if return_metadata:
        return result, filtered, table_hint
    return result


# A visual line is cut where a gap wider than one glyph height coincides with
# a jump in the text stream: the gutter between two columns, not a word space.
LINE_SEGMENT_GAP_RATIO = 1.0
LINE_SEGMENT_STREAM_JUMP = 8
LINE_SEGMENT_MIN_CHARS = 3


def _split_line_at_gaps(line: dict) -> list:
    """Cut a visual line where it crosses from one column into another.

    Narrow two-column gutters (ACL/IEEE papers leave ~16pt) and anything that
    spans them (a title, a wide table) defeat the full-height gutter search,
    so glyphs of both columns land in one line; each side must be placed and
    boxed on its own. Columns are far apart in the text stream while glyphs of
    one line are consecutive, which keeps wide justified word spaces intact.
    """
    whole = [{"text": line["text"], "bbox": line["bbox"]}]
    chars = [c for c in line["chars"] if not c["ch"].isspace()]
    if len(chars) < 2 * LINE_SEGMENT_MIN_CHARS:
        return whole
    min_gap = max(max(c["y1"] - c["y0"] for c in chars), 1.0) * LINE_SEGMENT_GAP_RATIO
    segments: list = [[chars[0]]]
    for prev, cur in zip(chars, chars[1:]):
        jump = abs(cur.get("i", 0) - prev.get("i", 0))
        if cur["x0"] - prev["x1"] > min_gap and jump > LINE_SEGMENT_STREAM_JUMP:
            segments.append([cur])
        else:
            segments[-1].append(cur)
    if len(segments) == 1 or any(len(seg) < LINE_SEGMENT_MIN_CHARS for seg in segments):
        return whole
    out = []
    for seg in segments:
        text = _join_line_glyphs(seg)
        if text.strip():
            out.append({"text": text, "bbox": _chars_bbox(seg)})
    return out or whole


def _native_stream_lines(chars: list, scale: float) -> list:
    """Preserve the PDF text stream's line fragments before ordering columns."""
    runs = []
    run = []
    for char in chars:
        if run:
            previous = run[-1]
            if (char["i"] != previous["i"] + 1
                    or abs(char["y0"] - previous["y0"]) > scale * 0.65
                    or char["x0"] < previous["x0"] - scale
                    or char["x0"] - previous["x1"] > scale * 1.35):
                runs.append(run)
                run = []
        run.append(char)
    if run:
        runs.append(run)
    return [
        {"text": text, "bbox": _chars_bbox(run)}
        for run in runs if (text := _join_line_glyphs(run))
    ]


def _three_column_lines(lines: list, width: float) -> list | None:
    """Require three repeated text margins before replacing the existing layout."""
    candidates = [
        x0 for line in lines for x0, _, x1, _ in [line["bbox"]]
        if width * 0.13 <= x1 - x0 <= width * 0.36
        and sum(c.isalpha() for c in line["text"]) >= 20
    ]
    tolerance = width * 0.022
    step = width * 0.28
    left = [x for x in candidates if x < width * 0.19]
    if not left:
        return None
    origin = max(left, key=lambda x: sum(abs(y - x) <= tolerance for y in left))
    starts = [origin]
    for i in (1, 2):
        band = [x for x in candidates if abs(x - (origin + step * i)) <= width * 0.075]
        if not band:
            return None
        starts.append(max(band, key=lambda x: sum(abs(y - x) <= tolerance for y in band)))
    if any(sum(abs(x - start) <= tolerance for x in candidates) < 6 for start in starts):
        return None

    boundaries = [start - width * 0.035 for start in starts[1:]]
    body_heights = [
        y1 - y0 for line in lines for x0, y0, x1, y1 in [line["bbox"]]
        if width * 0.13 <= x1 - x0 <= width * 0.36
        and sum(c.isalpha() for c in line["text"]) >= 20
        and any(abs(x0 - start) <= tolerance for start in starts)
    ]
    body_height = statistics.median(body_heights)
    columns = [[], [], []]
    spanning = []
    for line in lines:
        x0, y0, x1, y1 = line["bbox"]
        col = sum(x0 >= bound for bound in boundaries)
        tall_label = y1 - y0 > max((x1 - x0) * 1.5, body_height * 1.5)
        if (tall_label or y1 - y0 < body_height * 0.9
                or (col < 2 and x1 > boundaries[col] + width * 0.048)):
            spanning.append(line)
        else:
            columns[col].append(line)
    # Titles above the columns go first. Wide captions and footers go after
    # the body, where they cannot interrupt a paragraph in a neighboring column.
    top = max(line["bbox"][3] for col in columns for line in col)
    leading = [line for line in spanning if line["bbox"][3] >= top - width * 0.02]
    remaining = [line for line in spanning if line not in leading]
    return [sorted(group, key=lambda line: (-line["bbox"][3], line["bbox"][0]))
            for group in [leading, *columns, remaining] if group]


def _two_column_lines(lines: list, width: float) -> list | None:
    """Require repeated long prose on both sides of the central gutter."""
    mid = width / 2
    def prose(line):
        x0, _, x1, _ = line["bbox"]
        return width * .20 <= x1 - x0 <= width * .48 and sum(c.isalpha() for c in line["text"]) >= 24
    left = [line for line in lines if line["bbox"][2] <= mid and prose(line)]
    right = [line for line in lines if line["bbox"][0] >= mid and prose(line)]
    if min(len(left), len(right)) < 8:
        return None
    top = min(max(x["bbox"][3] for x in col) for col in (left, right))
    bottom = max(min(x["bbox"][1] for x in col) for col in (left, right))
    if top - bottom < width * .23:
        return None
    groups = [[], [], [], []]
    highest = max(x["bbox"][3] for x in left + right)
    lowest = min(x["bbox"][1] for x in left + right)
    for line in lines:
        x0, _, x1, y1 = line["bbox"]
        if y1 > highest + width * .025:
            index = 0
        elif y1 < lowest - width * .025 and line["text"].strip().isdecimal():
            index = 3
        elif x0 >= mid:
            index = 2
        elif x1 <= mid:
            index = 1
        elif y1 <= bottom:
            index = 3
        else:
            # An overlapping wide block makes this page ambiguous.
            return None
        groups[index].append(line)
    return [sorted(group, key=lambda line: (-line["bbox"][3], line["bbox"][0]))
            for group in groups if group]


def _render_native_runs(groups: list, scale: float) -> str:
    parts = []
    for group in groups:
        lines = []
        previous = None
        for line in group:
            x0, _, _, y1 = line["bbox"]
            value = line["text"]
            if previous and (previous[3] - y1 > scale * 1.7 or x0 - previous[0] > scale):
                lines.append("")
            if lines and lines[-1].endswith(("\ufffe", "\u00ad")) and value[:1].islower():
                lines[-1] = lines[-1][:-1] + value
            else:
                lines.append(value)
            previous = line["bbox"]
        parts.append("\n".join(lines))
    return "\n\n".join(parts)


def _painted_text_layer(page, raw) -> bool:
    """Reject OCR overlays and transparent text before trusting a raster-heavy page."""
    red, green, blue, alpha = (c_uint() for _ in range(4))
    painted = False
    try:
        for obj in page.get_objects():
            if obj.type != raw.FPDF_PAGEOBJ_TEXT:
                continue
            if raw.FPDFTextObj_GetTextRenderMode(obj.raw) != raw.FPDF_TEXTRENDERMODE_FILL:
                return False
            if (not raw.FPDFPageObj_GetFillColor(obj.raw, red, green, blue, alpha)
                    or alpha.value < 128):
                return False
            painted = True
    except Exception:
        return False
    return painted


def _native_page_runs(page, raw, *, raster_heavy: bool):
    """Return reliable visible text for mixed or consistently columned pages."""
    if raster_heavy and (not FILTER_HIDDEN_TEXT or not _painted_text_layer(page, raw)):
        return None
    textpage = None
    try:
        textpage = page.get_textpage()
        chars, width = _page_chars(textpage, page, raw)
        heights = [c["y1"] - c["y0"] for c in chars if c["y1"] > c["y0"]]
        if len(chars) < 600 or not heights or width <= 0:
            return None
        scale = statistics.median(heights)
        lines = _native_stream_lines(chars, scale)
        if raster_heavy:
            prose_lines = [ln for ln in lines if sum(c.isalpha() for c in ln["text"]) >= 22]
            if len(prose_lines) < 12 or _layout_garbled_line_fraction(
                "\n".join(ln["text"] for ln in prose_lines)
            ) > 0.15:
                return None
        ordered = _three_column_lines(lines, width)
        three_columns = bool(ordered)
        if not ordered and not raster_heavy:
            ordered = _two_column_lines(lines, width)
        if not ordered and not raster_heavy:
            return None
        groups = ordered or [lines]
        return _render_native_runs(groups, scale), [ln for group in groups for ln in group], three_columns
    except Exception:
        logger.debug("Native PDF line ordering failed; keeping the existing route", exc_info=True)
        return None
    finally:
        _close_pdfium_resource(textpage)


def _page_line_boxes(page, raw) -> list:
    """Visual lines of a text page as ``{"text", "bbox"}`` in PDF points.

    Lines are grouped per column so a two-column page does not fuse the
    columns' glyphs into one line. Any failure yields no lines, which only
    downgrades the page's locators to page numbers.
    """
    textpage = None
    try:
        textpage = page.get_textpage()
        chars, width = _page_chars(textpage, page, raw)
        if not chars:
            return []
        heights = [c["y1"] - c["y0"] for c in chars if c["y1"] - c["y0"] > 0]
        scale = (statistics.median(heights) if heights else 1.0) or 1.0
        lines = []
        for col in _split_columns(chars, scale, width):
            for ln in _group_lines_with_chars(col):
                lines.extend(_split_line_at_gaps(ln))
        return lines
    except Exception:
        logger.debug("line box extraction failed", exc_info=True)
        return []
    finally:
        _close_pdfium_resource(textpage)


def _business_fields_on_page(page, raw, geometry):
    if geometry is None:
        return []
    textpage = page.get_textpage()
    try:
        chars, _ = _page_chars(textpage, page, raw)
    finally:
        _close_pdfium_resource(textpage)
    rows = []
    for line in _group_lines_with_chars(chars):
        runs = []
        previous = None
        whitespace = []
        for glyph in line["chars"]:
            if glyph["ch"].isspace():
                whitespace.append(glyph)
                continue
            if previous is None or glyph["x0"] - previous["x1"] > max(8, line["h"] * 1.05):
                runs.append([])
            else:
                runs[-1].extend(whitespace)
            runs[-1].append(glyph)
            whitespace.clear()
            previous = glyph
        row = []
        for run in runs:
            indices = [glyph["i"] for glyph in run if not glyph["ch"].isspace()]
            if all(a < b for a, b in zip(indices, indices[1:])):
                # Space boxes can overlap the next glyph. Keep the PDF's
                # stream order when its visible letters already read left-to-right.
                run.sort(key=lambda glyph: glyph["i"])
            if text := _join_line_glyphs(run).strip():
                row.append({"text": text, "bbox": _chars_bbox(run)})
        rows.append(row)
    return extract_business_fields(rows, geometry)


def _page_geometry(page):
    try:
        return PageGeometry(page.get_cropbox(), page.get_rotation())
    except Exception:
        logger.debug("page geometry unavailable", exc_info=True)
        return None


def _effective_scale(page, scale: float, max_edge: int) -> float:
    """Reduce ``scale`` so the rendered long edge never exceeds ``max_edge`` px.

    Some scanned PDFs declare enormous page boxes; rendering those at the raw
    DPI scale produces 100+ MP JPEGs that exceed the gRPC message limit and are
    far higher resolution than OCR needs.
    """
    if max_edge <= 0:
        return scale
    width, height = page.get_size()
    longest_pt = max(float(width), float(height))
    if longest_pt <= 0:
        return scale
    return min(scale, max_edge / longest_pt)


def _render_page_to_jpeg(page, scale: float, quality: int, max_edge: int = 0) -> bytes:
    bitmap = None
    try:
        bitmap = page.render(scale=_effective_scale(page, scale, max_edge))
        img_obj = bitmap.to_pil()
        if img_obj.mode != "RGB":
            img_obj = img_obj.convert("RGB")
        buf = io.BytesIO()
        img_obj.save(buf, format="JPEG", quality=quality, optimize=True)
        return buf.getvalue()
    finally:
        _close_pdfium_resource(bitmap)


# --- Parallel scanned-page rendering --------------------------------------
# pdfium is NOT thread-safe (concurrent get_page on one document crashes), so
# we parallelise across *processes*: each worker opens its own PdfDocument from
# a temp file and renders an assigned slice of pages. This turns the serial
# per-page render (the dominant cost for big scanned PDFs — hours on
# CPU-constrained containers) into a near-linear speedup.

# PDFium retains decoded page resources on some inputs until its document closes.
# ReadStream therefore restarts the renderer every fixed-size batch; the bound
# is independent of total page count while retaining useful parallel work.
PDF_STREAM_RENDER_BATCH_PAGES = 16

# Per-worker document handle, populated by the pool initializer.
_WORKER_RENDER_DOC = None


def _render_pool_init(pdf_path: str) -> None:
    global _WORKER_RENDER_DOC
    import pypdfium2 as pdfium

    _WORKER_RENDER_DOC = pdfium.PdfDocument(pdf_path)


def _render_pool_task(args):
    index, scale, quality, max_edge = args
    page = _WORKER_RENDER_DOC[index]
    try:
        return index, _render_page_to_jpeg(page, scale, quality, max_edge)
    finally:
        _close_pdfium_resource(page)


def _select_mp_context():
    """Pick the safest available multiprocessing start method.

    ``forkserver`` forks workers from a clean, single-threaded server process,
    avoiding the fork-in-a-multithreaded-process hazards of the gRPC server.
    Falls back to ``fork`` and finally returns ``None`` (serial) when neither
    is available (e.g. Windows/dev).
    """
    import multiprocessing as mp

    for method in ("forkserver", "fork"):
        try:
            return mp.get_context(method)
        except ValueError:
            continue
    return None


def _render_pages_parallel(
    content: bytes, indices: list, scale: float, quality: int, max_edge: int, workers: int
) -> dict | None:
    """Render ``indices`` in parallel. Returns ``{index: jpeg_bytes}`` or None.

    Returns None to signal the caller to fall back to serial rendering (when
    parallelism is disabled, only one page is requested, or no usable
    multiprocessing start method exists).
    """
    if workers <= 1 or len(indices) <= 1:
        return None
    ctx = _select_mp_context()
    if ctx is None:
        return None

    import tempfile
    from concurrent.futures import ProcessPoolExecutor

    tmp_path = None
    try:
        with tempfile.NamedTemporaryFile(
            prefix="docreader_render_", suffix=".pdf", delete=False
        ) as tmp:
            tmp.write(content)
            tmp_path = tmp.name

        max_workers = min(workers, len(indices))
        tasks = [(i, scale, quality, max_edge) for i in indices]
        result: dict = {}
        with ProcessPoolExecutor(
            max_workers=max_workers,
            mp_context=ctx,
            initializer=_render_pool_init,
            initargs=(tmp_path,),
        ) as ex:
            for index, jpeg in ex.map(_render_pool_task, tasks, chunksize=4):
                result[index] = jpeg
        return result
    except Exception:
        logger.warning(
            "parallel page rendering failed; falling back to serial",
            exc_info=True,
        )
        return None
    finally:
        if tmp_path:
            try:
                os.unlink(tmp_path)
            except OSError:
                pass


def _write_pdf_temp_file(content: bytes) -> str:
    import tempfile

    path = None
    try:
        with tempfile.NamedTemporaryFile(
            prefix="docreader_stream_", suffix=".pdf", delete=False
        ) as tmp:
            path = tmp.name
            tmp.write(content)
        return path
    except Exception:
        if path is not None:
            _unlink_pdf_temp_file(path)
        raise


def _unlink_pdf_temp_file(path: str) -> None:
    try:
        os.unlink(path)
    except FileNotFoundError:
        pass
    except OSError:
        logger.warning("Failed to remove temporary PDF %s", path, exc_info=True)


def _iter_scanned_pages_from_open_pdf(
    pdf,
    indices: list[int],
    base_name: str,
    scale: float,
    quality: int,
    max_edge: int,
) -> Iterator[StreamedImage]:
    """Render one page at a time from an already-open PdfDocument."""
    for index in indices:
        with _PDFIUM_LOCK, parser_worker_limit(
            "pdf_render", CONFIG.pdf_render_max_workers
        ):
            page = pdf[index]
            try:
                image_bytes = _render_page_to_jpeg(page, scale, quality, max_edge)
            finally:
                _close_pdfium_resource(page)
        yield StreamedImage(
            ref_path=f"images/{base_name}_page_{index + 1}.jpg",
            image_data=image_bytes,
        )


def _iter_scanned_pages_serial_batch(
    pdf_path: str,
    indices: list[int],
    base_name: str,
    scale: float,
    quality: int,
    max_edge: int,
) -> Iterator[StreamedImage]:
    import pypdfium2 as pdfium

    with _PDFIUM_LOCK:
        pdf = pdfium.PdfDocument(pdf_path)
    try:
        yield from _iter_scanned_pages_from_open_pdf(
            pdf, indices, base_name, scale, quality, max_edge
        )
    finally:
        with _PDFIUM_LOCK:
            _close_pdfium_resource(pdf)


def _iter_scanned_pages_parallel_batch(
    pdf_path: str,
    indices: list[int],
    base_name: str,
    scale: float,
    quality: int,
    max_edge: int,
    workers: int,
    mp_context,
) -> Iterator[StreamedImage]:
    from concurrent.futures import ProcessPoolExecutor

    max_workers = min(workers, len(indices))
    window_size = max_workers * 2
    pending = deque()
    executor = None
    sent = False
    fallback = False

    # Hold the limiter until the executor has shut down, including when the
    # consumer cancels mid-batch. Otherwise another request could start a new
    # pool while the old worker processes still hold their PDFium documents.
    with parser_worker_limit("pdf_render", CONFIG.pdf_render_max_workers):
        try:
            executor = ProcessPoolExecutor(
                max_workers=max_workers,
                mp_context=mp_context,
                initializer=_render_pool_init,
                initargs=(pdf_path,),
            )
            indices_iter = iter(indices)
            for _ in range(window_size):
                try:
                    index = next(indices_iter)
                except StopIteration:
                    break
                pending.append(
                    executor.submit(
                        _render_pool_task,
                        (index, scale, quality, max_edge),
                    )
                )

            while pending:
                future = pending.popleft()
                index, image_bytes = future.result()
                try:
                    next_index = next(indices_iter)
                except StopIteration:
                    pass
                else:
                    pending.append(
                        executor.submit(
                            _render_pool_task,
                            (next_index, scale, quality, max_edge),
                        )
                    )
                sent = True
                yield StreamedImage(
                    ref_path=f"images/{base_name}_page_{index + 1}.jpg",
                    image_data=image_bytes,
                )
        except Exception:
            if sent:
                raise
            logger.warning(
                "parallel streamed PDF rendering failed before the first image; "
                "falling back to serial rendering for this batch",
                exc_info=True,
            )
            fallback = True
        finally:
            if executor is not None:
                for future in pending:
                    future.cancel()
                executor.shutdown(wait=True, cancel_futures=True)
                pending.clear()

    if fallback:
        yield from _iter_scanned_pages_serial_batch(
            pdf_path, indices, base_name, scale, quality, max_edge
        )


def _iter_scanned_pages_from_path(
    pdf_path: str,
    indices: list[int],
    base_name: str,
    scale: float,
    quality: int,
    max_edge: int,
    workers: int,
) -> Iterator[StreamedImage]:
    """Yield images in fixed-size batches to cap PDFium and result memory."""
    for start in range(0, len(indices), PDF_STREAM_RENDER_BATCH_PAGES):
        batch = indices[start : start + PDF_STREAM_RENDER_BATCH_PAGES]
        mp_context = _select_mp_context() if workers > 1 and len(batch) > 1 else None
        if workers > 1 and len(batch) > 1 and mp_context is not None:
            yield from _iter_scanned_pages_parallel_batch(
                pdf_path,
                batch,
                base_name,
                scale,
                quality,
                max_edge,
                workers,
                mp_context,
            )
        else:
            yield from _iter_scanned_pages_serial_batch(
                pdf_path, batch, base_name, scale, quality, max_edge
            )


def _render_scanned_pages(
    pdf, content: bytes, indices: list, scale: float, quality: int, max_edge: int
) -> dict:
    """Render the given (scanned) page indices to JPEG bytes.

    Tries process-parallel rendering first (big win for large scanned PDFs),
    transparently falling back to serial rendering on the already-open ``pdf``
    handle when parallelism is unavailable or fails.
    """
    parallel = _render_pages_parallel(
        content, indices, scale, quality, max_edge, CONFIG.pdf_render_parallelism
    )
    if parallel is not None:
        return parallel

    out: dict = {}
    for i in indices:
        page = pdf[i]
        try:
            out[i] = _render_page_to_jpeg(page, scale, quality, max_edge)
        finally:
            _close_pdfium_resource(page)
    return out


def _encode_rendered_page_images(rendered: dict, base_name: str) -> dict:
    """Encode rendered pages while releasing each raw JPEG immediately.

    ``_render_scanned_pages`` returns raw JPEG bytes because the render workers
    need that representation.  Keeping the raw mapping alive while building a
    second base64 mapping temporarily doubles the image memory for a scanned
    document.  Pop each page before encoding it so the parser retains only the
    representation that the gRPC response needs.
    """
    encoded = {}
    for index in sorted(rendered):
        image_bytes = rendered.pop(index)
        ref_path = f"images/{base_name}_page_{index + 1}.jpg"
        encoded[ref_path] = base64.b64encode(image_bytes).decode("utf-8")
    return encoded


def _select_embedded_images(
    meta: list,
    num_text_pages: int,
    *,
    min_pixels: int = EMBED_MIN_PIXELS,
    min_area_ratio: float = EMBED_MIN_AREA_RATIO,
    repeat_frac: float = EMBED_REPEAT_PAGE_FRAC,
    max_images: int = EMBED_MAX_IMAGES,
) -> list:
    """Decide which embedded-image candidates to keep (pure function).

    ``meta`` is a list of dicts with keys ``page``, ``width``, ``height``,
    ``area_ratio`` and ``hash``. Returns the indices (into ``meta``) to keep,
    after filtering by size, page-area share, cross-page repetition (logos /
    watermarks), exact in-page duplicates and a hard count cap.
    """
    from collections import defaultdict

    hash_pages = defaultdict(set)
    for m in meta:
        hash_pages[m["hash"]].add(m["page"])

    # A fraction is a minimum share: rounding down would classify an image
    # as repeated even when it appears on fewer pages than configured.
    repeat_threshold = (
        max(2, int((Decimal(str(repeat_frac)) * num_text_pages).to_integral_value(rounding=ROUND_CEILING)))
        if num_text_pages else 2
    )
    banned = {h for h, pages in hash_pages.items() if len(pages) >= repeat_threshold}

    kept: list = []
    seen = set()
    for idx, m in enumerate(meta):
        if m["area_ratio"] < min_area_ratio:
            continue
        if m["width"] < min_pixels or m["height"] < min_pixels:
            continue
        if m["hash"] in banned:
            continue
        key = (m["page"], m["hash"])
        if key in seen:
            continue
        seen.add(key)
        kept.append(idx)
        if len(kept) >= max_images:
            break
    return kept


def _decode_embedded_image_pil(obj):
    """Decode an embedded image the way a PDF viewer displays it.

    ``get_bitmap()`` returns the raw image plane and ignores any /SMask (soft
    transparency mask). Figures exported from plotting tools often store a
    black base plane with the visible content in the mask, so the raw plane
    decodes to an all-black rectangle. ``get_bitmap(render=True)`` renders the
    object through pdfium's imaging pipeline and carries the mask as an alpha
    channel; compositing over white then yields what the page looks like
    (JPEG cannot keep alpha, and pages render on white).

    The ``PdfBitmap`` is kept alive until pixels are copied: ``to_pil()``
    shares the pdfium buffer for RGBA/RGBX/L, and releasing the handle first
    would use-after-free. Opaque RGB/L images keep their mode so grayscale
    hashes and JPEGs stay single-channel.
    """
    from PIL import Image

    bitmap = None
    try:
        try:
            bitmap = obj.get_bitmap(render=True)
        except Exception:
            logger.warning(
                "get_bitmap(render=True) failed; falling back to raw decode",
                exc_info=True,
            )
            _close_pdfium_resource(bitmap)
            bitmap = obj.get_bitmap()
        pil = bitmap.to_pil()
        if pil.mode in ("RGBA", "LA", "PA"):
            src_mode = pil.mode
            rgba = pil.convert("RGBA")
            if rgba.getchannel("A").getextrema()[0] < 255:
                background = Image.new("RGBA", rgba.size, (255, 255, 255, 255))
                return Image.alpha_composite(background, rgba).convert("RGB")
            if src_mode == "LA":
                return rgba.convert("L")
            return rgba.convert("RGB")
        if pil.mode in ("RGB", "L"):
            return pil.copy()
        return pil.convert("RGB")
    finally:
        _close_pdfium_resource(bitmap)


def _extract_embedded_images(pdf, classes, raw, base_name: str, quality: int) -> dict:
    """Extract filtered embedded figures from native text pages.

    Returns ``{page_index: [(ref_path, base64_jpeg, y_top, bbox), ...]}`` ordered so
    callers can place figures after the page text in top-to-bottom order.
    """
    import hashlib

    text_indices = [i for i, c in enumerate(classes) if c == "text"]
    if not text_indices:
        return {}

    candidates: list = []
    meta: list = []
    for i in text_indices:
        page = pdf[i]
        try:
            width, height = page.get_size()
            page_area = float(width) * float(height)
            if page_area <= 0:
                continue
            geometry = _page_geometry(page)
            for object_index, obj in enumerate(page.get_objects()):
                if obj.type != raw.FPDF_PAGEOBJ_IMAGE:
                    continue
                try:
                    left, bottom, right, top = obj.get_bounds()
                    parent = obj.container
                    while parent is not None:
                        matrix = parent.get_matrix()
                        corners = [matrix.on_point(x, y)
                                   for x in (left, right) for y in (bottom, top)]
                        xs, ys = zip(*corners)
                        left, bottom, right, top = min(xs), min(ys), max(xs), max(ys)
                        parent = parent.container
                except Exception:
                    continue
                area_ratio = abs((right - left) * (top - bottom)) / page_area
                if area_ratio < EMBED_MIN_AREA_RATIO:
                    continue  # cheap skip before decoding (logos/decorations)
                try:
                    pil = _decode_embedded_image_pil(obj)
                except Exception:
                    continue
                try:
                    content_hash = hashlib.md5(pil.tobytes()).hexdigest()
                    bbox = geometry.bbox((left, bottom, right, top)) if geometry else None
                    candidates.append((i, object_index, top, bbox))
                    meta.append(
                        {
                            "page": i,
                            "width": pil.width,
                            "height": pil.height,
                            "area_ratio": area_ratio,
                            "hash": content_hash,
                        }
                    )
                finally:
                    pil.close()
        finally:
            _close_pdfium_resource(page)

    kept_idx = _select_embedded_images(meta, len(text_indices))
    if not kept_idx:
        return {}

    from collections import defaultdict

    result: dict = defaultdict(list)
    per_page_count: dict = defaultdict(int)
    max_edge = CONFIG.pdf_render_max_edge
    for idx in kept_idx:
        # Reopen only selected figures so rejected candidates do not retain pixels.
        page_i, object_index, y_top, bbox = candidates[idx]
        page = pdf[page_i]
        pil = None
        try:
            for index, obj in enumerate(page.get_objects()):
                if index == object_index:
                    pil = _decode_embedded_image_pil(obj)
                    break
            if pil is None:
                raise ValueError("Selected embedded image is no longer available")
            if pil.mode not in ("RGB", "L"):
                converted = pil.convert("RGB")
                pil.close()
                pil = converted
            if max_edge > 0 and max(pil.size) > max_edge:
                ratio = max_edge / max(pil.size)
                resized = pil.resize(
                    (max(1, int(pil.width * ratio)), max(1, int(pil.height * ratio)))
                )
                pil.close()
                pil = resized
            with io.BytesIO() as buf:
                pil.save(buf, format="JPEG", quality=quality, optimize=True)
                per_page_count[page_i] += 1
                fname = f"{base_name}_p{page_i+1}_img{per_page_count[page_i]}.jpg"
                ref_path = f"images/{fname}"
                result[page_i].append(
                    (ref_path, base64.b64encode(buf.getvalue()).decode("utf-8"), y_top, bbox)
                )
        finally:
            if pil is not None:
                pil.close()
            _close_pdfium_resource(page)

    # Top-to-bottom within each page (PDF y grows upward, so larger y first).
    for page_i in result:
        result[page_i].sort(key=lambda item: item[2], reverse=True)
    return result


def _strip_repeating_lines(texts: list, classes: list) -> list:
    """Remove running headers/footers that repeat across most text pages.

    Conservative: only the first/last non-empty line of each text page is a
    candidate, the line must be short, and it must appear on at least 60% of the
    text pages (and there must be enough pages to judge). Mirrors DeepDoc's
    cross-page "garbage set" idea without risking removal of real content.
    """
    from collections import Counter

    text_indices = [i for i, c in enumerate(classes) if c == "text"]
    if len(text_indices) < 4:
        return list(texts)

    counter: Counter = Counter()
    for i in text_indices:
        lines = [ln.strip() for ln in texts[i].splitlines() if ln.strip()]
        if not lines:
            continue
        for edge in {lines[0], lines[-1]}:
            if len(edge) <= 80:
                counter[edge] += 1

    threshold = max(2, int(len(text_indices) * 0.6))
    repeating = {line for line, count in counter.items() if count >= threshold}
    if not repeating:
        return list(texts)

    cleaned = []
    for i, text in enumerate(texts):
        if classes[i] != "text":
            cleaned.append(text)
            continue
        kept = [ln for ln in text.splitlines() if ln.strip() not in repeating]
        cleaned.append("\n".join(kept))
    return cleaned


class PDFScannedParser(BaseParser):
    """Render every PDF page to a JPEG image.

    Used as a robust last-resort fallback and for image-only PDFs. The Go App
    performs OCR on the extracted page images.
    """

    def parse_into_text(self, content: bytes) -> Document:
        import pypdfium2 as pdfium

        images = {}
        markdown_lines = []
        base_name = os.path.splitext(self.file_name or "document")[0]

        logger.info(
            "PDFScannedParser: Rendering PDF pages to JPEG images for %s",
            self.file_name,
        )

        try:
            # pdfium lock first, then the render worker limit — same order as
            # PDFParser._route so the two never deadlock against each other.
            with _PDFIUM_LOCK, parser_worker_limit(
                "pdf_render", CONFIG.pdf_render_max_workers
            ):
                pdf = pdfium.PdfDocument(content)
                try:
                    page_count = len(pdf)
                    scale = max(1, CONFIG.pdf_render_dpi) / 72
                    quality = _normalize_image_quality(CONFIG.pdf_jpeg_quality)

                    rendered = _render_scanned_pages(
                        pdf,
                        content,
                        list(range(page_count)),
                        scale,
                        quality,
                        CONFIG.pdf_render_max_edge,
                    )
                finally:
                    _close_pdfium_resource(pdf)

            source_blocks = []
            offset = 0
            images.update(_encode_rendered_page_images(rendered, base_name))
            for i in range(page_count):
                page_filename = f"{base_name}_page_{i+1}.jpg"
                ref_path = f"images/{page_filename}"
                line = f"![{page_filename}]({ref_path})"
                if markdown_lines:
                    offset += 2
                markdown_lines.append(line)
                source_blocks.append(
                    {
                        "start": offset,
                        "end": offset + len(line),
                        "locator": {"type": "pdf", "page": i + 1, "mapping": "exact"},
                    }
                )
                offset += len(line)

            text = "\n\n".join(markdown_lines)
            return Document(
                content=text,
                images=images,
                metadata={
                    "image_source_type": "scanned_pdf",
                    "page_count": page_count,
                },
                source_blocks=source_blocks,
            )
        except Exception as e:
            logger.exception("PDFScannedParser failed to parse PDF: %s", e)
            raise e

    def parse_stream(self, content: bytes) -> ParsedDocumentStream:
        """Return metadata first and lazily render each scanned page."""
        import pypdfium2 as pdfium

        base_name = os.path.splitext(self.file_name or "document")[0]
        with _PDFIUM_LOCK:
            pdf = pdfium.PdfDocument(content)
            try:
                page_count = len(pdf)
            finally:
                _close_pdfium_resource(pdf)

        markdown_lines = []
        source_blocks = []
        offset = 0
        for index in range(page_count):
            page_filename = f"{base_name}_page_{index + 1}.jpg"
            ref_path = f"images/{page_filename}"
            line = f"![{page_filename}]({ref_path})"
            if markdown_lines:
                offset += 2
            markdown_lines.append(line)
            source_blocks.append(
                {
                    "start": offset,
                    "end": offset + len(line),
                    "locator": {"type": "pdf", "page": index + 1, "mapping": "exact"},
                }
            )
            offset += len(line)

        document = Document(
            content="\n\n".join(markdown_lines),
            metadata={"image_source_type": "scanned_pdf", "page_count": page_count},
            source_blocks=source_blocks,
        )
        image_count = page_count
        if page_count == 0:
            return ParsedDocumentStream(document=document, image_count=0)

        scale = max(1, CONFIG.pdf_render_dpi) / 72
        quality = _normalize_image_quality(CONFIG.pdf_jpeg_quality)
        indices = list(range(page_count))

        pdf_path = _write_pdf_temp_file(content)
        return ParsedDocumentStream(
            document=document,
            image_count=image_count,
            images=_iter_scanned_pages_from_path(
                pdf_path,
                indices,
                base_name,
                scale,
                quality,
                CONFIG.pdf_render_max_edge,
                CONFIG.pdf_render_parallelism,
            ),
            _cleanup=lambda: _unlink_pdf_temp_file(pdf_path),
        )


class PDFParser(BaseParser):
    """Per-page router between native text extraction and scanned rendering.

    For each page:
      * native text page  -> keep its text layer (fast, pypdfium2)
      * scanned page      -> render to JPEG, tag ``image_source_type=scanned_pdf``
                             so the Go App OCRs it

    Hybrid documents interleave both in reading order. On any unexpected error
    the parser falls back to rendering all pages as images (safe last resort).

    Force-scanned mode (``pdf_force_scanned=true`` override or
    ``DOCREADER_PDF_FORCE_SCANNED=true`` env) skips classification and
    renders every page as an image.
    """

    def __init__(self, file_name: str = "", file_type=None, **kwargs):
        # Capture per-upload override before BaseParser consumes kwargs.
        self._docling_layout = str(kwargs.pop("pdf_docling_layout", "false")).lower() == "true"
        raw = kwargs.pop("pdf_force_scanned", None)
        super().__init__(file_name=file_name, file_type=file_type, **kwargs)
        # Priority: per-upload override > global env > default (False).
        if raw is not None:
            self._force_scanned = str(raw).strip().lower() in {
                "1", "true", "yes", "y", "on",
            }
        else:
            self._force_scanned = FORCE_SCANNED_PDF

    def parse_into_text(self, content: bytes) -> Document:
        # Force-scanned short-circuit: render every page as an image.
        if reason := _pdf_access_issue(content):
            logger.info("PDFParser: PDF access review (%s): %s", reason, self.file_name)
            return _restricted_pdf_review(self.file_name, self.file_type, reason)
        if self._docling_layout:
            if self._force_scanned:
                raise ValueError("Docling layout and force-scanned mode cannot be combined")
            from docreader.parser.docling_layout import parse_docling_layout
            return parse_docling_layout(content, self.file_name)
        if self._force_scanned:
            logger.info(
                "PDFParser: force scanned mode enabled for %s",
                self.file_name,
            )
            doc = PDFScannedParser(
                file_name=self.file_name, file_type=self.file_type
            ).parse_into_text(content)

            # Align metadata fields with automatic scanned route
            page_count = doc.metadata.get("page_count", 0)
            doc.metadata.update({
                "scanned_page_count": page_count,
                "text_page_count": 0,
                "embedded_image_count": 0,
                "vector_figure_count": 0,
            })
            return doc

        try:
            return self._route(content)
        except Exception:
            logger.exception(
                "PDFParser: per-page routing failed for %s; "
                "falling back to full image rendering",
                self.file_name,
            )
            return PDFScannedParser(
                file_name=self.file_name, file_type=self.file_type
            ).parse_into_text(content)

    def parse_stream(self, content: bytes) -> ParsedDocumentStream:
        """Prepare PDF metadata, then render scanned pages only as consumed."""
        if reason := _pdf_access_issue(content):
            document = _restricted_pdf_review(self.file_name, self.file_type, reason)
            return ParsedDocumentStream(document=document, image_count=0)
        if self._docling_layout:
            document = self.parse_into_text(content)
            return ParsedDocumentStream(document=document, image_count=0)
        if self._force_scanned:
            stream = PDFScannedParser(
                file_name=self.file_name, file_type=self.file_type
            ).parse_stream(content)
            page_count = stream.document.metadata.get("page_count", 0)
            stream.document.metadata.update(
                {
                    "scanned_page_count": page_count,
                    "text_page_count": 0,
                    "embedded_image_count": 0,
                    "vector_figure_count": 0,
                }
            )
            return stream

        try:
            with _PDFIUM_LOCK:
                document, scanned_indices = self._route_locked(
                    content, include_scanned_images=False
                )
        except Exception:
            logger.exception(
                "PDFParser: per-page streaming preparation failed for %s; "
                "falling back to full image rendering",
                self.file_name,
            )
            return PDFScannedParser(
                file_name=self.file_name, file_type=self.file_type
            ).parse_stream(content)

        image_count = len(document.images or {}) + len(scanned_indices)
        if not scanned_indices:
            return ParsedDocumentStream(document=document, image_count=image_count)

        scale = max(1, CONFIG.pdf_render_dpi) / 72
        quality = _normalize_image_quality(CONFIG.pdf_jpeg_quality)
        base_name = os.path.splitext(self.file_name or "document")[0]

        # Use a temporary source file for every stream mode so each fixed-size
        # batch can close its PdfDocument before the next batch starts. This
        # bounds PDFium's decoded-page cache independently of document length.
        pdf_path = _write_pdf_temp_file(content)
        return ParsedDocumentStream(
            document=document,
            image_count=image_count,
            images=_iter_scanned_pages_from_path(
                pdf_path,
                scanned_indices,
                base_name,
                scale,
                quality,
                CONFIG.pdf_render_max_edge,
                CONFIG.pdf_render_parallelism,
            ),
            _cleanup=lambda: _unlink_pdf_temp_file(pdf_path),
        )

    def _route(self, content: bytes) -> Document:
        # Serialize all pdfium work: see _PDFIUM_LOCK. Holding it for the whole
        # route (both the text pass and the render pass) is what prevents the
        # concurrent-upload deadlock; the trailing markdown assembly is cheap
        # pure-Python so keeping it inside the lock costs nothing meaningful.
        with _PDFIUM_LOCK:
            document, _scanned_indices = self._route_locked(content)
        return document

    def _route_locked(
        self, content: bytes, *, include_scanned_images: bool = True
    ) -> tuple[Document, list[int]]:
        import pypdfium2 as pdfium
        import pypdfium2.raw as pdfium_r

        base_name = os.path.splitext(self.file_name or "document")[0]
        scale = max(1, CONFIG.pdf_render_dpi) / 72
        quality = _normalize_image_quality(CONFIG.pdf_jpeg_quality)

        pdf = pdfium.PdfDocument(content)
        images: dict = {}
        resources = ExitStack()
        table_rows, table_count = {}, 0
        form_fields = {}
        table_detector = None
        detector_attempted = False
        ocr_pages = {}
        ocr_texts = {}
        ocr_source_blocks = {}
        revision_pages = {}
        figure_ocr = {}
        try:
            page_count = len(pdf)

            # Pass 1: cheap text extraction + image-area classification.
            texts: list = []
            classes: list = []
            three_column_pages: list = []
            vector_clips: dict = {}
            figure_evidence: dict = {}
            rank_profile = map_rank_profile(content) if RENDER_VECTOR_FIGURES else None
            line_boxes: dict = {}
            geometries: dict = {}
            order_reader = None
            for i in range(page_count):
                page = pdf[i]
                try:
                    geometries[i] = _page_geometry(page)
                    plain = _extract_page_text(page)
                    ratio = _page_image_area_ratio(page, pdfium_r)
                    cls = _classify_page(ratio, len(plain.strip()))
                    if cls != "scanned" and geometries[i] is not None:
                        try:
                            if marks := find_revision_marks(page, pdfium_r, geometries[i]):
                                revision_pages[i + 1] = marks
                        except Exception:
                            logger.warning("PDF revision mark check failed on page %d", i + 1, exc_info=True)
                    native = None
                    if LAYOUT_ORDERING and len(plain.strip()) >= 600:
                        native = _native_page_runs(page, pdfium_r, raster_heavy=cls == "scanned")
                    if native is not None:
                        text, boxes, three_columns = native
                        if cls == "scanned":
                            cls = "mixed"
                        if three_columns:
                            three_column_pages.append(i + 1)
                        if SOURCE_BOXES:
                            line_boxes[i] = boxes
                    elif cls == "text" and LAYOUT_ORDERING:
                        plain_well_formed = _plain_is_well_formed(plain)
                        displaced_inline = _has_displaced_inline_runs(page, pdfium_r)
                        if plain_well_formed and not displaced_inline and not _page_has_filtered_text(
                            page, pdfium_r
                        ):
                            text = plain
                        else:
                            layout, filtered_text, table_hint = _extract_layout_text(
                                page, pdfium_r, return_metadata=True
                            )
                            if displaced_inline and not filtered_text:
                                # Use the installed mature geometry backend instead
                                # of repairing words with lexical substitutions.
                                try:
                                    if order_reader is None:
                                        import pdfplumber
                                        order_reader = resources.enter_context(pdfplumber.open(io.BytesIO(content)))
                                    ordered = order_reader.pages[i].extract_text() or ""
                                    if _preserves_source_words(plain, ordered):
                                        layout = ordered
                                        logger.info("PDF stream-order recovery on page %d", i + 1)
                                except Exception:
                                    logger.warning("PDF stream-order recovery unavailable on page %d", i + 1, exc_info=True)
                            if filtered_text:
                                # The plain layer may contain hidden or
                                # off-page prompt-injection text.  Once the
                                # layout path proves that filtering occurred,
                                # never re-introduce that layer as a fallback.
                                text = layout
                            elif layout and ((displaced_inline and _preserves_source_words(plain, layout)) or (not displaced_inline and not _should_prefer_plain(
                                plain, layout, allow_structured_rows=table_hint
                            ))):
                                text = layout
                            else:
                                text = plain
                    else:
                        text = plain
                    if cls in ("text", "mixed"):
                        clips = _extract_vector_figure_clips(
                            page,
                            i,
                            plain,
                            pdfium_r,
                            base_name,
                            scale,
                            quality,
                            CONFIG.pdf_render_max_edge,
                            figure_evidence,
                            rank_profile,
                        )
                        if clips:
                            vector_clips[i] = clips
                            for ref_path, b64, _y, _cap, _bbox in clips:
                                images[ref_path] = b64
                    text = _postprocess_pdf_text(text)
                    if cls == "text":
                        try:
                            if not detector_attempted:
                                detector_attempted = True
                                import pdfplumber
                                table_detector = resources.enter_context(pdfplumber.open(io.BytesIO(content)))
                            if table_detector is not None:
                                detector_page = table_detector.pages[i]
                                try:
                                    structured = _ruled_table_page(
                                        page, pdfium_r, detector_page, geometries[i]
                                    )
                                finally:
                                    detector_page.close()
                                if structured is not None:
                                    text, table_rows[i], count = structured
                                    table_count += count
                        except Exception:
                            logger.warning("Ruled-table extraction failed on page %d; using PDF text", i + 1, exc_info=True)
                    if cls == "text" and SOURCE_BOXES and i not in line_boxes:
                        line_boxes[i] = _page_line_boxes(page, pdfium_r)
                    if cls == "text" and is_business_form_candidate(plain):
                        try:
                            if fields := _business_fields_on_page(page, pdfium_r, geometries[i]):
                                form_fields[i] = fields
                        except Exception:
                            logger.warning("Business-field extraction failed on page %d; retaining text", i + 1, exc_info=True)
                    if cls in ("text", "mixed") and vector_clips.get(i):
                        text = _inject_figure_markdown_before_captions(
                            text, vector_clips[i]
                        )
                finally:
                    _close_pdfium_resource(page)
                texts.append(text)
                classes.append(cls)

            scan_sequence_gaps = _scan_sequence_gaps(pdf, pdfium_r, texts, classes, geometries)
            texts = _strip_repeating_lines(
                texts, ["table" if i in table_rows else cls for i, cls in enumerate(classes)]
            )
            render_indices = [i for i, c in enumerate(classes) if c in ("scanned", "mixed")]

            if LOCAL_SCANNED_OCR:
                from docreader.parser.pdf_local_ocr import recognize_page

                for i in render_indices:
                    if classes[i] != "scanned":
                        continue
                    try:
                        page = pdf[i]
                        try:
                            jpeg = _render_page_to_jpeg(page, scale, quality, CONFIG.pdf_render_max_edge)
                        finally:
                            _close_pdfium_resource(page)
                        ocr_texts[i], ocr_pages[i + 1], ocr_source_blocks[i] = recognize_page(jpeg)
                    except Exception:
                        logger.warning("Local PDF OCR failed on page %d; retaining the page image", i + 1, exc_info=True)
                        ocr_pages[i + 1] = {"status": "failed", "reason": "page_ocr_error"}

            # Pass 2: render only the scanned pages (heavy work, rate-limited).
            # ReadStream defers this work until after its metadata frame and
            # renders pages incrementally; unary Read keeps the materialized
            # response path for compatibility.
            if render_indices and include_scanned_images:
                with parser_worker_limit("pdf_render", CONFIG.pdf_render_max_workers):
                    rendered = _render_scanned_pages(
                        pdf,
                        content,
                        render_indices,
                        scale,
                        quality,
                        CONFIG.pdf_render_max_edge,
                    )
                images.update(_encode_rendered_page_images(rendered, base_name))

            # Pass 3: extract embedded figures from native text pages so the Go
            # App can OCR/caption them (logos/watermarks/tiny images filtered).
            embedded: dict = {}
            if EXTRACT_EMBEDDED_IMAGES:
                embedded = _extract_embedded_images(
                    pdf, classes, pdfium_r, base_name, quality
                )
                for page_index, refs in embedded.items():
                    figure_boxes = [clip[4] for clip in vector_clips.get(page_index, [])]
                    embedded[page_index] = [
                        (ref, b64, y, box) for ref, b64, y, box in refs
                        if not box or not any(
                            fig[0] <= box[0] and fig[1] <= box[1]
                            and fig[2] >= box[2] and fig[3] >= box[3] for fig in figure_boxes
                        )
                    ]
                    for ref_path, b64, _y, _bbox in embedded[page_index]:
                        images[ref_path] = b64
                if embedded and LOCAL_SCANNED_OCR and LOCAL_FIGURE_OCR_LIMIT:
                    figure_ocr = _ocr_embedded_figures(pdf, embedded, max(scale, 4), quality)
        finally:
            try:
                resources.close()
            finally:
                _close_pdfium_resource(pdf)

        # Assemble markdown in reading order, recording where each page's
        # text lands so citations can point back at the page (and paragraph).
        embedded_count = 0
        vector_figure_count = 0
        blocks = []
        source_blocks = []
        image_source_types = {}
        multimodal_excluded = {}
        figure_captions = {}
        offset = 0

        def place(part: str) -> int:
            nonlocal offset
            if blocks:
                offset += 2  # the "\n\n" separator
            start = offset
            blocks.append(part)
            offset += len(part)
            return start

        for i in range(page_count):
            page_only = {"type": "pdf", "page": i + 1, "mapping": "exact"}
            if ocr_text := ocr_texts.get(i):
                start = place(ocr_text)
                for block in ocr_source_blocks[i]:
                    source_blocks.append({
                        "start": start + block["start"],
                        "end": start + block["end"],
                        "locator": {**page_only, **block["locator"]},
                    })
            if classes[i] != "scanned":
                stripped = texts[i].strip()
                if stripped:
                    start = place(stripped)
                    if i in table_rows:
                        cursor = 0
                        for row, bbox in table_rows[i]:
                            at = stripped.find(row, cursor)
                            if at < 0:
                                continue
                            if cursor < at:
                                source_blocks.append({"start": start + cursor, "end": start + at, "locator": page_only})
                            cursor = at + len(row)
                            source_blocks.append({
                                "start": start + at, "end": start + cursor,
                                "locator": {**page_only, "bbox": bbox},
                            })
                        if cursor < len(stripped):
                            source_blocks.append({"start": start + cursor, "end": start + len(stripped), "locator": page_only})
                    else:
                        source_blocks.extend(
                            page_blocks(
                                stripped, start, i + 1, line_boxes.get(i) or [], geometries.get(i)
                            )
                        )
                    for ref_path, _b64, _y, caption, bbox in vector_clips.get(i, []):
                        figure_captions[ref_path] = caption
                        image_source_types[ref_path] = "pdf_text_layer"
                        marker = f"![{os.path.basename(ref_path)}]({ref_path})"
                        position = stripped.find(marker)
                        if position >= 0:
                            source_blocks.append({
                                "start": start + position, "end": start + position + len(marker),
                                "locator": {**page_only, "bbox": bbox},
                            })
                if i in form_fields:
                    place("**Document fields**")
                    for field in form_fields[i]:
                        part = f"{field.key}: {field.value}"
                        start = place(part)
                        source_blocks.append({
                            "start": start, "end": start + len(part),
                            "locator": {**page_only, "bbox": field.bbox},
                        })
                vector_figure_count += len(vector_clips.get(i, []))
                page_images = list(embedded.get(i, []))
                page_images.sort(key=lambda item: item[2], reverse=True)
                for ref_path, _b64, _y, bbox in page_images:
                    image_source_types[ref_path] = "pdf_text_layer"
                    fname = os.path.basename(ref_path)
                    part = f"![{fname}]({ref_path})"
                    start = place(part)
                    source_blocks.append(
                        {"start": start, "end": start + len(part),
                         "locator": {**page_only, "bbox": bbox} if bbox else page_only}
                    )
                    embedded_count += 1
            if classes[i] in ("scanned", "mixed"):
                page_filename = f"{base_name}_page_{i+1}.jpg"
                ref_path = f"images/{page_filename}"
                image_source_types[ref_path] = (
                    "scanned_pdf" if classes[i] == "scanned" else "pdf_text_layer"
                )
                if classes[i] == "mixed":
                    multimodal_excluded[ref_path] = "mixed_pdf_full_page"
                part = f"![{page_filename}]({ref_path})"
                start = place(part)
                source_blocks.append(
                    {"start": start, "end": start + len(part), "locator": page_only}
                )

        # Every part is already stripped, so the join needs no trimming and
        # the recorded offsets stay exact.
        content_text = "\n\n".join(blocks)

        scanned_count = classes.count("scanned")
        metadata = {
            "page_count": page_count,
            "pdf_ruled_table_count": table_count,
            "pdf_ruled_table_row_count": sum(map(len, table_rows.values())),
            "pdf_business_field_count": sum(map(len, form_fields.values())),
            "scanned_page_count": scanned_count,
            "mixed_page_count": classes.count("mixed"),
            "three_column_pages": json.dumps(three_column_pages),
            "pdf_page_routes": json.dumps(classes),
            "text_page_count": page_count - scanned_count,
            "embedded_image_count": embedded_count,
            "vector_figure_count": vector_figure_count,
            "image_source_type": "scanned_pdf" if scanned_count else "pdf_text_layer",
            "image_source_types": json.dumps(image_source_types, ensure_ascii=False),
        }
        if figure_evidence:
            corroborate_package_labels(figure_evidence, content_text)
            metadata["pdf_figure_evidence"] = json.dumps(figure_evidence, ensure_ascii=False)
        if figure_captions:
            metadata["pdf_figure_captions"] = json.dumps(figure_captions, ensure_ascii=False)
        if multimodal_excluded:
            metadata["image_multimodal_excluded"] = json.dumps(multimodal_excluded)
        if revision_pages:
            metadata["pdf_revision_pages"] = json.dumps(revision_pages, ensure_ascii=False)
        if scan_sequence_gaps:
            metadata["pdf_scan_sequence_gaps"] = json.dumps(scan_sequence_gaps)
        if ocr_pages:
            metadata["pdf_local_ocr_pages"] = json.dumps(ocr_pages)
        if figure_ocr:
            metadata["pdf_local_figure_ocr"] = json.dumps(figure_ocr, ensure_ascii=False)

        logger.info(
            "PDFParser: %s -> %d pages (%d scanned, %d text), "
            "embedded_images=%d, content_len=%d",
            self.file_name,
            page_count,
            scanned_count,
            page_count - scanned_count,
            embedded_count,
            len(content_text),
        )
        document = Document(
            content=content_text,
            images=images,
            metadata=metadata,
            source_blocks=source_blocks,
        )
        return document, render_indices
