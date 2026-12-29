import json

import pytest
from PIL import Image, ImageDraw

from docreader.models.document import Document
from docreader.parser.parse_manifest import finalize_parse_manifest
from docreader.parser.pdf_raster_tables import raster_table_review_rows


def _line(x, y, text):
    return y, x, x + 62, text, y - 4, y + 4


def test_raster_grid_groups_cells_and_preserves_original_box():
    image = Image.new("L", (300, 240), 255)
    draw = ImageDraw.Draw(image)
    for y in (20, 80, 140, 200):
        draw.line((30, y, 270, y), fill=0, width=2)
    draw.line((125, 20, 125, 200), fill=0, width=2)
    lines = [_line(40, 36, "Field"), _line(145, 36, "Value"),
             _line(40, 90, "Net benefits"), _line(150, 95, "-$4.5"),
             _line(40, 155, "Annualized"), _line(150, 158, "N/A")]
    rows = raster_table_review_rows(image, lines)
    assert [row["text"] for row in rows] == ["Field | Value", "Net benefits | -$4.5", "Annualized | N/A"]
    assert rows[1]["cells"][0]["bbox"][2] == rows[1]["cells"][1]["bbox"][0]
    assert rows[1]["bbox"][1] == 80 / 240
    assert raster_table_review_rows(image, lines[::2]) == []
    assert raster_table_review_rows(Image.new("L", image.size, 255), lines) == []


def test_full_page_rules_outside_table_do_not_override_aligned_grid():
    image = Image.new("L", (320, 400), 255)
    draw = ImageDraw.Draw(image)
    for y in (30, 38, 360):
        draw.line((15, y, 305, y), fill=0)
    for y in (72, 132, 210, 290):
        draw.line((48, y, 276, y), fill=0)
    draw.line((135, 72, 135, 290), fill=0)
    lines = [_line(55, 90, "Field"), _line(145, 90, "Value"),
             _line(55, 150, "Charges"), _line(145, 150, "No charge"),
             _line(55, 234, "Timeline"), _line(145, 234, "Five days")]
    rows = raster_table_review_rows(image, lines)
    assert [row["text"] for row in rows] == ["Field | Value", "Charges | No charge", "Timeline | Five days"]
    assert rows[0]["bbox"] == pytest.approx([48 / 320, 72 / 400, 277 / 320, 132 / 400], abs=1.1 / 320)


def test_scanned_and_embedded_table_review_does_not_change_document_text():
    image = "![figure](images/page.jpg)"
    text = f"Original page prose.\n\n{image}"
    bbox = [0.15, 0.2, 0.85, 0.28]
    rows = [{"text": "Costs | -$4.5", "bbox": bbox,
             "cells": [{"text": "-$4.5", "bbox": [0.5, 0.2, 0.85, 0.28]}]}]
    from_scan = {"pdf_local_ocr_pages": json.dumps({"1": {"status": "transcribed", "table_candidates": rows}})}
    from_figure = {"pdf_local_figure_ocr": json.dumps({"images/page.jpg": {"status": "transcribed", "table_candidates": rows}})}
    for metadata in (from_scan, from_figure):
        document = Document(content=text, metadata=metadata, source_blocks=[
            {"start": 0, "end": len(text), "locator": {"type": "pdf", "page": 1}},
        ])
        finalize_parse_manifest(document, file_type="pdf")
        assert document.content == text
        block, = [block for block in document.parse_manifest.blocks
                  if any(issue.code == "pdf_raster_table_candidates" for issue in block.issues)]
        assert block.status == "manual_review"
        issue, = [issue for issue in block.issues if issue.code == "pdf_raster_table_candidates"]
        assert issue.details["candidates"] == rows
        assert issue.block_id == block.id
