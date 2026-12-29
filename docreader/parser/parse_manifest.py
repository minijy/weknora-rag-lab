"""Derive a conservative region manifest from every parser result."""

import hashlib
import json
import re
from typing import Any, Dict, Iterable, Optional

from docreader.models.document import Document
from docreader.models.parse_manifest import (
    DocumentParseManifest,
    ParseBlock,
    ParseIssue,
    ParseQualityReport,
    rebuild_parse_report,
)
from docreader.parser.docx_revision_marks import docx_revision_marks


_IMAGE = re.compile(r"!\[[^\]]*\]\([^\n)]+\)")
_FORMULA = re.compile(
    r"(?:\$\$[\s\S]+?\$\$)|(?:\\\[[\s\S]+?\\\])"
    # A closing inline dollar cannot open a following price.
    r"|(?<!\\)\$(?![\s$])(?:\\.|[^$\n])+?(?<!\s)\$(?![0-9])"
)
_TABLE_LINE = re.compile(r"^\s*\|.*\|\s*$")
_HEADING = re.compile(r"^\s{0,3}#{1,6}\s+")


def _locator_for(start: int, end: int, source_blocks: Iterable[dict]) -> Dict[str, Any]:
    best: Optional[dict] = None
    best_overlap = 0
    for source in source_blocks:
        try:
            overlap = max(0, min(end, int(source["end"])) - max(start, int(source["start"])))
        except (KeyError, TypeError, ValueError):
            continue
        exact_region = source.get("locator", {}).get("bbox") and (
            int(source["start"]) == start and int(source["end"]) == end
        )
        if overlap > best_overlap or (overlap == best_overlap and exact_region):
            best, best_overlap = source, overlap
    locator = (best or {}).get("locator", {})
    return dict(locator) if isinstance(locator, dict) else {}


def _classify(text: str) -> tuple[str, str, str, list[ParseIssue]]:
    stripped = text.strip()
    if _IMAGE.fullmatch(stripped):
        issue = ParseIssue(
            code="multimodal_required",
            message="Image content requires OCR, caption, chart or formula analysis",
            retryable=True,
        )
        return "image", "multimodal_classifier", "pending", [issue]
    if _FORMULA.search(stripped):
        # The formula is present in the parser's source-derived Markdown. No
        # dedicated formula OCR/OCSR has run on this text region, so do not
        # claim that a specialized formula engine handled it.
        return "formula", "parser_output.formula", "completed", []
    lines = stripped.splitlines()
    if lines and all(_TABLE_LINE.match(line) for line in lines if line.strip()):
        # Preserve the fact this came through the selected file parser. Table
        # recognition here classifies output; it is not itself a table OCR
        # engine.
        return "table", "parser_output.table", "completed", []
    if _HEADING.match(stripped):
        return "heading", "text", "completed", []
    if re.match(r"^\s*(?:第[一二三四五六七八九十百千0-9]+条|Article\s+\d+)", stripped, re.I):
        return "legal_clause", "legal_text", "completed", []
    return "text", "text", "completed", []


def _segments(content: str) -> list[tuple[int, int]]:
    """Split on blank lines, while keeping adjacent Markdown table rows together."""
    matches = re.finditer(r"\S[\s\S]*?(?=\n[ \t]*\n|\Z)", content)
    return [(m.start(), m.start() + len(m.group().rstrip())) for m in matches]


def _atomic_segments(content: str) -> list[tuple[int, int]]:
    """Split images/formulas out of prose so mixed paragraphs are traceable."""
    out: list[tuple[int, int]] = []
    for start, end in _segments(content):
        paragraph = content[start:end]
        if all(_TABLE_LINE.match(line) for line in paragraph.splitlines() if line.strip()):
            out.append((start, end))
            continue
        special = sorted(
            [*_IMAGE.finditer(paragraph), *_FORMULA.finditer(paragraph)],
            key=lambda match: match.start(),
        )
        cursor = 0
        for match in special:
            if match.start() < cursor:
                continue
            if paragraph[cursor : match.start()].strip():
                out.append((start + cursor, start + match.start()))
            out.append((start + match.start(), start + match.end()))
            cursor = match.end()
        if paragraph[cursor:].strip():
            out.append((start + cursor, end))
    return out


def finalize_parse_manifest(
    document: Document,
    *,
    file_name: str = "",
    file_type: str = "",
    parser: str = "builtin",
    source_content: bytes | None = None,
) -> Document:
    """Attach a manifest without overwriting a richer engine-native manifest."""
    docx_reviews = []
    if file_type == "docx" and source_content is not None:
        marks, truncated = docx_revision_marks(source_content)
        for i, mark in enumerate(marks, 1):
            block_id = f"docx-revision-{i}"
            locator = {"type": "docx", "block": mark["block"], "mapping": "exact"} if mark["block"] else {}
            docx_reviews.append(ParseBlock(
                id=block_id,
                kind="revision_mark",
                start=len(document.content),
                end=len(document.content),
                status="manual_review",
                route="docx.tracked_revision",
                locator=locator,
                issues=[ParseIssue(
                    code="docx_unresolved_revision",
                    message="Tracked change in the original. Verify the adopted wording before publishing.",
                    details={**mark, **({"more_revisions": True} if i == 1 and truncated else {})},
                    block_id=block_id,
                )],
            ))
    if document.parse_manifest is not None:
        if docx_reviews and not any(block.route == "docx.tracked_revision" for block in document.parse_manifest.blocks):
            document.parse_manifest.blocks.extend(docx_reviews)
            rebuild_parse_report(document.parse_manifest)
        return document

    ocr_pages = json.loads((document.metadata or {}).get("pdf_local_ocr_pages", "{}"))
    figures = json.loads((document.metadata or {}).get("pdf_figure_evidence", "{}"))
    figure_ocr = json.loads((document.metadata or {}).get("pdf_local_figure_ocr", "{}"))
    blocks: list[ParseBlock] = []
    pages_with_ocr_review = set()
    pages_with_table_review = set()
    for seq, (start, end) in enumerate(_atomic_segments(document.content)):
        text = document.content[start:end]
        kind, route, status, issues = _classify(text)
        locator = _locator_for(start, end, document.source_blocks)
        attributes = {"text_sha1": hashlib.sha1(text.encode("utf-8")).hexdigest()}
        if kind == "image":
            reference = text.strip().partition("](")[2].removesuffix(")")
            if reading := figure_ocr.get(reference):
                attributes["pdf_local_figure_ocr"] = reading["status"]
                if reading.get("candidates"):
                    status = "manual_review"
                    issues.append(ParseIssue(
                        code="pdf_figure_ocr_candidates",
                        message="Check extracted figure text against the corresponding original page region.",
                        details=reading,
                    ))
                elif reading["status"] in ("failed", "deferred"):
                    issues.append(ParseIssue(
                        code="pdf_figure_ocr_" + reading["status"],
                        message="Local figure OCR did not finish. Original region remains available for review.",
                        retryable=True,
                        details=reading,
                    ))
            if figure := figures.get(reference):
                attributes["pdf_figure_evidence"] = figure
                if reason := figure.get("review_reason"):
                    status = "manual_review"
                    issues.append(ParseIssue(
                        code=reason,
                        message="Figure has source labels whose interpretation needs review",
                        retryable=False,
                    ))
        page = locator.get("page")
        ocr = ocr_pages.get(str(page))
        table_rows = reading.get("table_candidates") if kind == "image" and reading else None
        if not table_rows and ocr and page not in pages_with_table_review:
            table_rows = ocr.get("table_candidates")
            if table_rows:
                pages_with_table_review.add(page)
        if table_rows:
            status = "manual_review"
            issues.append(ParseIssue(
                code="pdf_raster_table_candidates",
                message="Check the proposed table rows and cells against the original page before publishing.",
                details={"candidates": table_rows},
            ))
        if ocr:
            attributes["pdf_local_ocr"] = ocr["status"]
            if kind != "image" and ocr["status"] == "transcribed":
                route = "pdf.local_ocr"
            elif kind == "image" and ocr["status"] != "transcribed":
                issues.append(ParseIssue(
                    code="pdf_local_ocr_" + ocr["status"],
                    message="Local page OCR produced no usable text; original raster retained for review",
                    retryable=ocr["status"] == "failed",
                ))
            if ocr.get("review_candidates") and page not in pages_with_ocr_review:
                pages_with_ocr_review.add(page)
                status = "manual_review"
                issues.append(ParseIssue(
                    code="pdf_local_ocr_colored_ink",
                    message="Colored ink overlaps printed text. Verify alternative readings against the original page.",
                    details={"method": "red_ink_filter", "candidates": ocr["review_candidates"]},
                ))
        digest = hashlib.sha1(f"{start}:{end}:{text}".encode("utf-8")).hexdigest()[:12]
        block_id = f"b{seq:06d}-{digest}"
        for issue in issues:
            issue.block_id = block_id
        blocks.append(
            ParseBlock(
                id=block_id,
                kind=kind,
                start=start,
                end=end,
                status=status,
                route=route,
                locator=locator,
                attributes=attributes,
                issues=issues,
            )
        )

    revisions = json.loads((document.metadata or {}).get("pdf_revision_pages", "{}"))
    for page, marks in revisions.items():
        block_id = f"pdf-revision-{page}"
        blocks.append(ParseBlock(
            id=block_id,
            kind="revision_mark",
            start=len(document.content),
            end=len(document.content),
            status="manual_review",
            route="pdf.vector_revision_mark",
            locator={"type": "pdf", "page": int(page), "mapping": "exact"},
            issues=[ParseIssue(
                code="pdf_vector_revision_marks",
                message="Potential strikeouts. Verify which text belongs to the adopted version before publishing.",
                details=marks,
                block_id=block_id,
            )],
        ))

    sequence_gaps = json.loads((document.metadata or {}).get("pdf_scan_sequence_gaps", "[]"))
    for page in sequence_gaps:
        block_id = f"pdf-scan-sequence-gap-{page}"
        blocks.append(ParseBlock(
            id=block_id,
            kind="page",
            start=len(document.content),
            end=len(document.content),
            status="manual_review",
            route="pdf.scan_sequence_gap",
            locator={"type": "pdf", "page": page, "mapping": "exact"},
            issues=[ParseIssue(
                code="pdf_scan_sequence_gap",
                message="This numbered page between scanned pages contains only repeated margin text. Verify whether the original omits content.",
                block_id=block_id,
            )],
        ))

    # Some parsers expose extracted images outside Markdown. Record them even
    # when there is no textual placeholder, so they cannot disappear silently.
    markdown_images = sum(1 for block in blocks if block.kind == "image")
    for idx, ref in enumerate((document.images or {}).keys()):
        if idx < markdown_images:
            continue
        block_id = f"image-{idx:06d}"
        issue = ParseIssue(
            code="multimodal_required",
            message="Extracted image has not yet been semantically analysed",
            retryable=True,
            block_id=block_id,
        )
        blocks.append(
            ParseBlock(
                id=block_id,
                kind="image",
                start=len(document.content),
                end=len(document.content),
                status="pending",
                route="multimodal_classifier",
                attributes={"reference": ref},
                issues=[issue],
            )
        )

    document.parse_manifest = DocumentParseManifest(
        parser=parser or "builtin",
        file_name=file_name,
        file_type=file_type,
        blocks=blocks + docx_reviews,
        report=ParseQualityReport(status="completed"),
    )
    rebuild_parse_report(document.parse_manifest)
    return document


def parse_manifest_json(document: Document) -> str:
    if document.parse_manifest is None:
        return ""
    return document.parse_manifest.model_dump_json(exclude_none=True)

