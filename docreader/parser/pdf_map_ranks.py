"""Match printed rank glyphs to source PDF polygons on a verified map layout."""

import ctypes
from functools import lru_cache
import hashlib
import json
import math
from pathlib import Path
import re


_PROFILE_PATH = Path(__file__).with_name("data") / "usgs_fs20233030_outlines.json"
_RANK = re.compile(r"^(?:[1-9]|[1-8]\d|9[0-3])(?:\*\*)?$")
_FIGURE = re.compile(r"^Figure\s+(\d+)\s*[.:]", re.I)


@lru_cache(maxsize=1)
def _profile():
    return json.loads(_PROFILE_PATH.read_text(encoding="utf-8"))


def map_rank_profile(content):
    """Activate the named geography only on its reviewed source revision."""
    profile = _profile()
    return profile if hashlib.sha256(content).hexdigest() == profile["source_sha256"] else None


def _rings(obj, raw):
    count = raw.FPDFPath_CountSegments(obj)
    matrix = obj.get_matrix()
    x, y = ctypes.c_float(), ctypes.c_float()
    rings, ring = [], []
    linear = True
    for index in range(count):
        segment = raw.FPDFPath_GetPathSegment(obj, index)
        kind = raw.FPDFPathSegment_GetType(segment)
        if kind == raw.FPDF_SEGMENT_MOVETO:
            if linear and len(ring) >= 4:
                rings.append(ring)
            ring = []
            linear = True
        elif kind != raw.FPDF_SEGMENT_LINETO:
            # A curve needs flattening before point containment is meaningful.
            linear = False
        if raw.FPDFPathSegment_GetPoint(segment, ctypes.byref(x), ctypes.byref(y)):
            ring.append(matrix.on_point(x.value, y.value))
        else:
            linear = False
        if raw.FPDFPathSegment_GetClose(segment):
            if linear and len(ring) >= 4:
                rings.append(ring)
            ring = []
    # PDF filling implicitly closes every open subpath.
    if linear and len(ring) >= 4:
        rings.append(ring)
    return rings


def _contains_point(ring, x, y):
    inside = False
    x0, y0 = ring[-1]
    for x1, y1 in ring:
        if (y0 > y) != (y1 > y) and x < x0 + (x1 - x0) * (y - y0) / (y1 - y0):
            inside = not inside
        x0, y0 = x1, y1
    return inside


def _box(points):
    xs, ys = zip(*points)
    return min(xs), min(ys), max(xs), max(ys)


def _contains_box(outer, inner, slack=0):
    return (
        outer[0] - slack <= inner[0] and outer[1] - slack <= inner[1]
        and outer[2] + slack >= inner[2] and outer[3] + slack >= inner[3]
    )


def _edge_distance(ring, x, y):
    nearest = math.inf
    x0, y0 = ring[-1]
    for x1, y1 in ring:
        dx, dy = x1 - x0, y1 - y0
        length = dx * dx + dy * dy
        if length:
            t = max(0.0, min(1.0, ((x - x0) * dx + (y - y0) * dy) / length))
            nearest = min(nearest, math.hypot(x - x0 - t * dx, y - y0 - t * dy))
        x0, y0 = x1, y1
    return nearest


def _locate_ranks(page, raw, crop, lines):
    ranks = []
    legend_tops = [line["bbox"][3] for line in lines
                   if line["text"].strip().casefold() == "explanation"]
    legend_top = min(legend_tops, default=crop[1])
    for line in lines:
        text = line["text"].strip()
        if (_RANK.fullmatch(text) and line["bbox"][1] > legend_top
                and _contains_box(crop, line["bbox"])):
            left, bottom, right, top = line["bbox"]
            ranks.append((text, line["bbox"], ((left + right) / 2, (bottom + top) / 2)))
    hits = [[] for _ in ranks]
    for obj in page.get_objects(filter=[raw.FPDF_PAGEOBJ_PATH], max_depth=1):
        bounds = obj.get_bounds()
        if not _contains_box(crop, bounds, slack=1):
            continue
        near = [i for i, (_, _, (x, y)) in enumerate(ranks)
                if bounds[0] <= x <= bounds[2] and bounds[1] <= y <= bounds[3]]
        if not near or raw.FPDFPath_CountSegments(obj) < 15:
            continue
        fill = ctypes.c_int()
        stroke = raw.FPDF_BOOL()
        if not raw.FPDFPath_GetDrawMode(obj, ctypes.byref(fill), ctypes.byref(stroke)) or not fill.value:
            continue
        rings = _rings(obj, raw)
        for i in near:
            x, y = ranks[i][2]
            inside = [ring for ring in rings if _contains_point(ring, x, y)]
            if len(inside) != 1 or _edge_distance(inside[0], x, y) < 0.65:
                continue
            boundary = _box(inside[0])
            if (boundary[2] - boundary[0]) * (boundary[3] - boundary[1]) > 20:
                hits[i].append(boundary)
    out = []
    for (text, glyph_box, _), boundaries in zip(ranks, hits):
        if not boundaries:
            continue
        # PDF fills can draw the same coastline twice with small rounding changes.
        boundary = max(boundaries, key=lambda b: (b[2] - b[0]) * (b[3] - b[1]))
        if any(max(abs(a - b) for a, b in zip(boundary, other)) > 1.0 for other in boundaries):
            continue
        out.append((text, glyph_box, boundary))
    return out, [(rank, box) for rank, box, _ in ranks]


def _assign_names(ranks, reference):
    if len(ranks) < len(reference) * 0.8:
        return {}
    x = min(box[0] for _, _, box in ranks)
    y = min(box[1] for _, _, box in ranks)
    right = max(box[2] for _, _, box in ranks)
    top = max(box[3] for _, _, box in ranks)
    resolved = {}
    collisions = set()
    for rank, glyph_box, box in ranks:
        scaled = ((box[0] - x) / (right - x), (box[1] - y) / (top - y),
                  (box[2] - x) / (right - x), (box[3] - y) / (top - y))
        scores = sorted((max(abs(a - b) for a, b in zip(scaled, expected)), name)
                        for name, expected in reference.items())
        distance, name = scores[0]
        if distance > 0.012 or scores[1][0] < max(0.014, 5 * distance):
            continue
        if name in resolved:
            collisions.add(name)
        resolved[name] = (rank, glyph_box, box)
    return {name: item for name, item in resolved.items() if name not in collisions}


def match_map_ranks(page, raw, page_number, caption, crop, lines, geometry, profile, evidence):
    figure = _FIGURE.match(caption)
    if not figure:
        return
    kind = next((kind for kind in ("state", "region")
                 if figure[1] in profile[f"{kind}_figures_by_page"].get(str(page_number), [])), None)
    if not kind:
        return
    state_map = kind == "state"
    ranks, marks = _locate_ranks(page, raw, crop, lines)
    found = _assign_names(ranks, profile["states" if state_map else "regions"])
    evidence["mapped_ranks"] = {
        name: {"rank": rank, "glyph_bbox": geometry.bbox(glyph_box), "boundary_bbox": geometry.bbox(boundary)}
        for name, (rank, glyph_box, boundary) in sorted(found.items())
    }
    evidence["map_level"] = kind
    if not state_map:
        evidence["territory_names"] = profile["region_names"]
    joined = set(found) | (set(evidence["printed_callouts"]) if state_map else set())
    evidence["unverified_areas"] = sorted(set(profile[f"{kind}_expected"]) - joined)
    assigned = {box for _, box, _ in found.values()}
    evidence["unmatched_rank_marks"] = [
        {"rank": rank, "glyph_bbox": geometry.bbox(box)}
        for rank, box in marks if box not in assigned
    ]
    if not evidence["unverified_areas"] and not evidence["unmatched_rank_marks"]:
        evidence.pop("review_reason", None)
