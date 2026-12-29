"""Transcribe raster PDF pages and restore simple two-column reading order."""

def _reading_order(lines, width):
    # A cut must separate two sustained columns. Short headings, footers and
    # page-wide lines are placed before or after the columns by their height.
    def partition(cut):
        left = [line for line in lines if line[2] <= cut]
        right = [line for line in lines if line[1] >= cut]
        spanning = [line for line in lines if line[1] < cut < line[2]]
        return left, right, spanning

    def gutter_cost(groups):
        left, right, spanning = groups
        return len(spanning), -min(len(left), len(right))

    cuts = (partition(width * n / 100) for n in range(38, 63))
    left, right, spanning = min(cuts, key=gutter_cost)
    if min(len(left), len(right)) < max(4, len(lines) / 5) or len(spanning) > len(lines) / 6:
        return [sorted(lines)]

    groups = []
    for heading in sorted(spanning):
        for column in (left, right):
            groups.append(sorted(line for line in column if line[0] < heading[0]))
            column[:] = [line for line in column if line[0] >= heading[0]]
        groups.append([heading])
    return groups + [sorted(left), sorted(right)]


def _render_lines(groups, width, height):
    """Return OCR prose and offset ranges tied to normalized page boxes."""
    parts, ranges = [], []
    offset = 0
    for group in groups:
        if not group:
            continue
        for i, line in enumerate(group):
            if parts:
                separator = "\n\n" if i == 0 else "\n"
                previous = parts[-1]
                if i and len(previous) > 1 and previous[-1] == "-" and (
                    "a" <= previous[-2] <= "z" and "a" <= line[3][0] <= "z"
                ):
                    parts[-1] = previous[:-1]
                    ranges[-1]["end"] -= 1
                    offset -= 1
                    separator = ""
                parts.append(separator)
                offset += len(separator)
            _, x0, x1, text, y0, y1 = line
            bbox = [min(1.0, max(0.0, value)) for value in (x0 / width, y0 / height, x1 / width, y1 / height)]
            locator = {"bbox": bbox} if bbox[0] < bbox[2] and bbox[1] < bbox[3] else {}
            parts.append(text)
            ranges.append({"start": offset, "end": offset + len(text), "locator": locator})
            offset += len(text)
    return "".join(parts), ranges


def _colored_ink_candidates(image, primary, engine):
    """Offer a bounded second reading where red ink overlaps printed text."""
    import numpy as np
    from PIL import Image

    pixels = np.array(image.convert("RGB"), dtype=np.int16)
    red = (pixels[:, :, 0] >= 120) & (
        pixels[:, :, 0] - pixels[:, :, 1] >= 35
    ) & (pixels[:, :, 0] - pixels[:, :, 2] >= 35)
    if not 0.0005 <= red.mean() <= 0.12:
        return []

    pixels[red] = 255
    alternate = engine(Image.fromarray(pixels.astype(np.uint8)), use_cls=True)
    if alternate.txts is None or alternate.boxes is None or alternate.scores is None:
        return []
    width, height = image.size
    baseline = {"".join(text.split()) for text in (primary.txts if primary.txts is not None else ())}
    candidates = []
    for box, text, score in zip(alternate.boxes, alternate.txts, alternate.scores, strict=True):
        text = text.strip()
        if not 3 <= len(text) <= 180 or score < 0.85 or "".join(text.split()) in baseline:
            continue
        x0 = max(0, int(box[:, 0].min()))
        y0 = max(0, int(box[:, 1].min()))
        x1 = min(width, int(box[:, 0].max()) + 1)
        y1 = min(height, int(box[:, 1].max()) + 1)
        if x0 >= x1 or y0 >= y1 or red[y0:y1, x0:x1].mean() < 0.005:
            continue
        candidates.append({
            "text": text,
            "bbox": [x0 / width, y0 / height, x1 / width, y1 / height],
            "model_score": round(float(score), 4),
        })
    return sorted(candidates, key=lambda candidate: -candidate["model_score"])[:8]


def recognize_page(jpeg: bytes, *, check_colored_ink: bool = True) -> tuple[str, dict, list[dict]]:
    from io import BytesIO

    from PIL import Image

    from docreader.parser.image_preprocess import _engine

    with Image.open(BytesIO(jpeg)) as image:
        engine = _engine()
        output = engine(image, use_cls=True)
        width, height = image.size
        try:
            candidates = _colored_ink_candidates(image, output, engine) if check_colored_ink else []
        except Exception:
            import logging

            logging.getLogger(__name__).warning("Alternate colored ink OCR failed", exc_info=True)
            candidates = []
    if output.txts is None or output.boxes is None or output.scores is None:
        return "", {"status": "no_text", "review_candidates": candidates}, []

    lines, scores = [], []
    for box, raw, score in zip(output.boxes, output.txts, output.scores, strict=True):
        text = raw.strip()
        if text:
            lines.append((
                float(box[:, 1].mean()), float(box[:, 0].min()), float(box[:, 0].max()),
                text, float(box[:, 1].min()), float(box[:, 1].max()),
            ))
            scores.append(float(score))
    if not lines:
        return "", {"status": "no_text", "review_candidates": candidates}, []

    text, ranges = _render_lines(_reading_order(lines, width), width, height)
    report = {"status": "transcribed", "line_count": len(lines),
              "mean_model_score": round(sum(scores) / len(scores), 4),
              "review_candidates": candidates}
    # Parked for the generalization rebuild. See docs/architecture/weknora-generalization-handoff.md.
    # try:
    #     from docreader.parser.pdf_raster_tables import raster_table_review_rows
    # 
    #     with Image.open(BytesIO(jpeg)) as image:
    #         table_rows = raster_table_review_rows(image, lines)
    #     if table_rows:
    #         report["table_candidates"] = table_rows
    # except Exception:
    #     # Optional review metadata cannot displace successful OCR.
    #     import logging
    #     logging.getLogger(__name__).warning("Raster table candidate detection failed", exc_info=True)
    return text, report, ranges


def recognize_figure(jpeg: bytes, page_bbox) -> dict:
    """Keep unverified figure text with boxes in original page coordinates."""
    body, report, ranges = recognize_page(jpeg, check_colored_ink=False)
    left, top, right, bottom = page_bbox

    def page_box(box):
        x0, y0, x1, y1 = box
        return [left + x0 * (right - left), top + y0 * (bottom - top),
                left + x1 * (right - left), top + y1 * (bottom - top)]

    candidates = []
    for span in ranges[:64]:
        if not (box := span["locator"].get("bbox")):
            continue
        candidates.append({
            "text": body[span["start"]:span["end"]],
            "bbox": page_box(box),
        })
    figure = {"status": report["status"], "line_count": report.get("line_count", 0),
              "candidate_limit_reached": len(ranges) > 64, "candidates": candidates}
    if table_rows := report.get("table_candidates"):
        figure["table_candidates"] = [
            {**row, "bbox": page_box(row["bbox"]),
             "cells": [{**cell, "bbox": page_box(cell["bbox"])} for cell in row["cells"]]}
            for row in table_rows
        ]
    return figure
