"""Lay out caption-owned PDF graphics, including disjoint maps and legends."""

import re
from dataclasses import dataclass


_LEGEND = re.compile(r"^(?:EXPLANATION|LEGEND|KEY|图例)\s*[:：]?$", re.I)


@dataclass(frozen=True)
class Graphic:
    box: tuple
    kind: str


def _union(boxes):
    return (min(b[0] for b in boxes), min(b[1] for b in boxes),
            max(b[2] for b in boxes), max(b[3] for b in boxes))


def _overlap(a0, a1, b0, b1):
    return max(0, min(a1, b1) - max(a0, b0))


def _intersects(a, b):
    return bool(_overlap(a[0], a[2], b[0], b[2]) and _overlap(a[1], a[3], b[1], b[3]))


def _contains(a, b, pad=0):
    return a[0] - pad <= b[0] and a[1] - pad <= b[1] and a[2] + pad >= b[2] and a[3] + pad >= b[3]


def collect_graphics(page, raw, width, height):
    """Keep actual graphics, with simple rectangles available as plot frames."""
    graphics = {}
    for obj in page.get_objects(
        filter=[raw.FPDF_PAGEOBJ_PATH, raw.FPDF_PAGEOBJ_FORM, raw.FPDF_PAGEOBJ_IMAGE],
        max_depth=1,
    ):
        x0, y0, x1, y1 = obj.get_bounds()
        if not (0 <= x0 < x1 <= width + 1 and -1 <= y0 < y1 <= height + 1):
            continue
        w, h = x1 - x0, y1 - y0
        if w >= 0.93 * width or h >= 0.66 * height:
            continue
        box = (x0, y0, x1, y1)
        if obj.type == raw.FPDF_PAGEOBJ_IMAGE:
            kind = "image" if w >= 50 and h >= 38 else None
        elif obj.type == raw.FPDF_PAGEOBJ_FORM:
            children = raw.FPDFFormObj_CountObjects(obj)
            kind = "form" if w >= 32 and h >= 27 and any(
                raw.FPDFPageObj_GetType(raw.FPDFFormObj_GetObject(obj, index))
                in (raw.FPDF_PAGEOBJ_PATH, raw.FPDF_PAGEOBJ_IMAGE)
                for index in range(children)
            ) else None
        else:
            segments = raw.FPDFPath_CountSegments(obj)
            if segments >= 9 and w >= 7 and h >= 5:
                kind = "path"
            elif segments >= 4 and w >= 105 and h >= 48:
                kind = "frame"
            elif h >= 9 and w >= 0.1:
                kind = "detail"
            else:
                kind = None
        if kind:
            key = (kind, *(round(v, 1) for v in box))
            graphics[key] = Graphic(box, kind)
    return list(graphics.values())


def prose_columns(lines):
    """Find repeated prose margins so a single chart label is never a veto."""
    runs = [
        line["bbox"] for line in lines
        if sum(c.isalpha() for c in line["text"]) >= 22
        and len(line["text"].split()) >= 4
        and line["bbox"][2] - line["bbox"][0] >= 85
    ]
    return [
        b for b in runs
        if sum(abs(other[0] - b[0]) <= 9 and abs(other[1] - b[1]) <= 47
               and abs(other[1] - b[1]) >= 6 for other in runs) >= 2
    ]


def _caption_lane(caption, captions, width, height):
    left, bottom, right, top = caption["bbox"]
    lane_left, lane_right, ceiling = 0, width, height
    for other in captions:
        if other is caption:
            continue
        x0, y0, x1, _ = other["bbox"]
        overlap = _overlap(left, right, x0, x1)
        if abs(y0 - bottom) <= 23 and overlap == 0:
            if x1 <= left:
                lane_left = max(lane_left, (x1 + left) / 2 - 9)
            elif x0 >= right:
                lane_right = min(lane_right, (right + x0) / 2 + 9)
        if y0 > top + 22 and overlap >= 0.24 * min(right - left, x1 - x0):
            ceiling = min(ceiling, y0 - 2)
    return lane_left, lane_right, ceiling


def _figure_core(objects, caption, lane, height):
    left, bottom, right, top = caption["bbox"]
    lane_left, lane_right, ceiling = lane
    floor = top + 0.5
    # Graphic layouts with a side caption can extend just below it. Require
    # a complex shape spanning its vertical level and sitting to the right.
    side_caption = any(
        g.kind == "path" and g.box[0] >= left + 48 and g.box[2] > right + 55
        and g.box[1] < bottom - 8 and g.box[3] > top + 80
        and g.box[1] >= bottom - 82 and g.box[3] < ceiling
        for g in objects
    )
    if side_caption:
        floor = bottom - 80
    candidates = [g for g in objects if _contains(
        (lane_left, floor, lane_right, min(ceiling, top + height * 0.52)),
        g.box, pad=1
    )]
    paths = [g.box for g in candidates if g.kind in ("path", "image", "form")]
    frames = [g.box for g in candidates if g.kind == "frame" and (
        any(_contains(g.box, path, pad=5) for path in paths)
        or sum(_contains(g.box, item.box, pad=2) for item in candidates
               if item.kind == "detail") >= 18
    )]
    distinct = [b for b in paths if not any(_contains(f, b, pad=3) for f in frames)]
    components = frames + distinct
    # Plot frames, true figures, and sets of map paths can serve as seeds.
    seeds = [b for b in components if (
        _overlap(left, right, b[0], b[2]) >= min(18, (b[2] - b[0]) * 0.55)
        and (b[1] <= top + 100 or len(components) >= 4)
    )]
    if not seeds:
        return None
    major = max(seeds, key=lambda b: (b[2] - b[0]) * (b[3] - b[1]))
    # Enclosing frames supersede curve fragments. Nearby grounded objects
    # extend the bounds, including detached islands and separate panels.
    group = [b for b in components if _intersects(
        (major[0] - 107, major[1] - 95, major[2] + 107, major[3] + 110), b
    )]
    # Map tiles form multiple adjacent bands. A second pass joins detached
    # insets once the main map's bounds have been established.
    if len(group) >= 3 or side_caption:
        extent = _union(group)
        group = [b for b in components if _intersects(
            (extent[0] - 72, extent[1] - 55, extent[2] + 72, extent[3] + 72), b
        )]
    core = _union(group)
    if core[2] - core[0] < 65 or core[3] - core[1] < 36:
        return None
    return core, side_caption


def _with_legend(core, lines, lane, caption_top):
    left, bottom, right, top = core
    lane_left, lane_right, ceiling = lane
    headings = [line["bbox"] for line in lines if _LEGEND.match(line["text"].strip())
                and left - 55 <= line["bbox"][0] <= right + 104
                and caption_top + 4 <= line["bbox"][1] <= min(ceiling, top + 6)
                and line["bbox"][3] >= bottom - 63]
    legend_lines = set()
    for heading in headings:
        if heading[0] >= right - 2 or heading[2] <= left + 2:
            # An external legend has its own text column beside the plot.
            zone = (max(lane_left, heading[0] - 39), max(caption_top + 4, heading[1] - 86),
                    min(lane_right, heading[2] + 90), heading[3] + 2)
        else:
            # Rank keys can be stacked underneath a map, below the heading.
            zone = (max(lane_left, heading[0] - 108), max(caption_top + 4, heading[1] - 75),
                    min(lane_right, heading[2] + 110), heading[3] + 2)
        legend_lines.add(heading)
        legend_lines.update(line["bbox"] for line in lines if _contains(zone, line["bbox"], pad=1))
    return _union([core, *legend_lines]), legend_lines


def _side_caption_lines(caption, lines):
    left, cursor, right, top = caption["bbox"]
    matched = set()
    for line in sorted(lines, key=lambda row: -row["bbox"][3]):
        box = line["bbox"]
        if abs(box[0] - left) <= 5 and cursor - 6 <= box[3] <= cursor + 3:
            matched.add(box)
            cursor = box[1]
    return matched


def figure_box(caption, captions, graphics, lines, prose, width, height):
    """Resolve the graphic, supporting labels and separate legend in page space."""
    lane = _caption_lane(caption, captions, width, height)
    found = _figure_core(graphics, caption, lane, height)
    if not found:
        return None
    core, side_caption = found
    left, bottom, right, top = core
    caption_top = caption["bbox"][3]
    expanded, legend_lines = _with_legend(core, lines, lane, caption_top)
    left, bottom, right, top = expanded
    caption_lines = _side_caption_lines(caption, lines) if side_caption else set()
    barriers = [box for box in prose if box not in legend_lines and box not in caption_lines]
    lane_left, lane_right, ceiling = lane
    left = max(lane_left, left - 41)
    if side_caption:
        left = min(left, max(lane_left, caption["bbox"][0] - 3))
    right = min(lane_right, right + 9)
    top = min(ceiling, top + 11)
    for line in lines:
        x0, y0, x1, _ = line["bbox"]
        if expanded[3] + 0.8 < y0 < top and _overlap(left, right, x0, x1) >= 12:
            if sum(char.isalpha() for char in line["text"]) >= 8:
                top = y0 - 0.75
    # A plot's axis title and a map's colour key often occupy the space
    # between the graphic and the caption, with little or no vector geometry.
    if side_caption:
        bottom = max(0, min((b[1] for b in caption_lines), default=bottom) - 4)
    else:
        bottom = caption_top + 0.6
    # Restrict extra whitespace to the enclosing graphic, stopping before
    # body columns. A graphic whose core itself crosses prose is rejected.
    for x0, y0, x1, y1 in barriers:
        if not _intersects((left, bottom, right, top), (x0, y0, x1, y1)):
            continue
        if x1 <= core[0] - 2:
            left = max(left, x1 + 1)
        elif x0 >= expanded[2] + 2:
            right = min(right, x0 - 1)
        elif y0 >= core[3] + 1:
            top = min(top, y0 - 1)
        elif y1 <= core[1] - 1:
            bottom = max(bottom, y1 + 1)
    box = (left, bottom, right, top)
    if not _contains(box, core):
        return None
    if any(_overlap(left, right, b[0], b[2]) >= 12 and
           _overlap(bottom, top, b[1], b[3]) >= 2 for b in barriers):
        return None
    return box
