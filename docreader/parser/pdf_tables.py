"""Detect ruled PDF tables and render only cells backed by visible PDF glyphs."""

from dataclasses import dataclass
import re


@dataclass(frozen=True)
class TableRow:
    text: str
    bbox: tuple | None


def _inside(char, box):
    x0, y0, x1, y1 = box
    return x0 <= (char["x0"] + char["x1"]) / 2 < x1 and y0 <= (char["y0"] + char["y1"]) / 2 < y1


def _pdf_box(box, height):
    left, top, right, bottom = box
    return left, height - bottom, right, height - top


def _line(cells):
    return "| " + " | ".join(cells) + " |"


def detect_ruled_tables(page):
    # Dense vector figures can contain thousands of edges. Reject them before
    # running intersection detection and leave their old extraction path intact.
    edges = page.edges
    if len(edges) > 3000 or len(edges) < 6:
        return []
    tables = [t for t in page.find_tables() if len(t.rows) >= 2 and len(t.columns) >= 2]

    def contains_cell(outer, inner):
        x0, top, x1, bottom = inner.bbox
        return any(
            left <= x0 and y0 <= top and right >= x1 and y1 >= bottom
            for left, y0, right, y1 in outer.cells
        )

    nested = [inner for inner in tables if any(
        outer is not inner and contains_cell(outer, inner) for outer in tables
    )]
    if nested:
        # Highlights are painted rectangles, but PDF table finders expose
        # their edges as rules. Keep thin filled rules and stroked borders.
        def is_highlight(obj):
            return (obj.get("object_type") == "rect" and obj.get("fill") and not obj.get("stroke")
                    and min(obj.get("width", 0), obj.get("height", 0)) >= 2)

        without_highlights = {t.bbox for t in page.filter(
            lambda obj: not is_highlight(obj)
        ).find_tables()}
        tables = [table for table in tables if table not in nested or table.bbox in without_highlights or
                  not any(outer.bbox in without_highlights and contains_cell(outer, table) for outer in tables)]
    return sorted(tables, key=lambda t: t.bbox[1])


_LIMIT_HEADING = re.compile(r"(?:MIN|TYP(?:ICAL)?|MAX|(?:TESTED|DESIGN) LIMIT(?:\(\d+\))?)", re.I)


def _specification_header(rows, glyphs, height, cell_text):
    """Pair repeated limit columns with their visible group headings."""
    if len(rows) < 3:
        return None
    top, leaves = rows[:2]
    labels = leaves[0]
    positions = [i for i, label in enumerate(labels) if _LIMIT_HEADING.fullmatch(label)]
    if len(positions) < 4 or len(positions) % 2:
        return None
    first, last = positions[0], positions[-1]
    if positions != list(range(first, last + 1)):
        return None
    if not any(label.upper() in ("PARAMETER", "SYMBOL") for label in top[0][:first]):
        return None
    # Read group names straight across the upper cells. PDF line detection can
    # project lower vertical rules through the model name and split it.
    header = list(top[0])
    half = len(positions) // 2
    groups = (positions[:half], positions[half:])
    for group in groups:
        boxes = [box for box in top[1][group[0]:group[-1] + 1] if box]
        if not boxes:
            return None
        region = _pdf_box((boxes[0][0], min(b[1] for b in boxes),
                           boxes[-1][2], max(b[3] for b in boxes)), height)
        model = re.sub(r"\s+", " ", cell_text([c for c in glyphs if _inside(c, region)])).strip()
        if not re.fullmatch(r"[\w., -]{2,50}", model) or not any(c.isalpha() for c in model):
            return None
        for i in group:
            header[i] = f"{model} / {labels[i]}"
    return header


def _numeric_band_rows(columns):
    """Recover aligned numeric baselines within a vertically unruled grid."""
    if len(columns) < 3 or any(len(col) < 3 for col in columns):
        return None
    if len({len(col) for col in columns}) != 1:
        return None
    rows = []
    for entries in zip(*columns):
        texts = [t.strip() for t, _ in entries]
        if not all(re.fullmatch(r"[+−-]?\d+(?:\.\d+)?|∞", t) for t in texts):
            return None
        boxes = [box for _, box in entries]
        centers = [(b[1] + b[3]) / 2 for b in boxes]
        if max(centers) - min(centers) > 2.5:
            return None
        rows.append(TableRow(_line(texts), (min(b[0] for b in boxes), min(b[1] for b in boxes),
                                            max(b[2] for b in boxes), max(b[3] for b in boxes))))
    return rows


def render_table(table, height, chars, cell_text, cell_lines=None):
    """Return Markdown rows and the glyphs consumed by these actual cells."""
    bounds = _pdf_box(table.bbox, height)
    glyphs = [c for c in chars if _inside(c, bounds)]
    remaining = set(range(len(glyphs)))
    width = len(table.columns)
    rows = []
    cells_with_boxes = []
    for row in table.rows:
        cells = []
        lines = []
        for bbox in row.cells:
            box = _pdf_box(bbox, height) if bbox is not None else None
            indices = sorted(i for i in remaining if box is not None and _inside(glyphs[i], box))
            remaining.difference_update(indices)
            selected = [glyphs[i] for i in indices]
            chars_in_cell = cell_text(selected)
            if cell_lines:
                lines.append(cell_lines(selected))
            cells.append(re.sub(r"\s+", " ", chars_in_cell).strip().replace("|", r"\|"))
        if len(cells) != width:
            return [], bounds
        recovered = _numeric_band_rows(lines) if lines else None
        if recovered:
            rows.extend(recovered)
            continue
        if any(cells):
            rows.append(TableRow(_line(cells), _pdf_box(row.bbox, height)))
            cells_with_boxes.append((cells, row.cells))
    if any(glyphs[i]["ch"].strip() for i in remaining) or len(rows) < 2:
        return [], bounds

    # An explicit row-number label followed by numbered rows identifies a
    # real header without guessing from font weight or every first row.
    if len(rows) == len(cells_with_boxes) and len(rows) >= 2:
        headings = cells_with_boxes[0][0]
        ordinal = re.sub(r"[\s.]", "", headings[0]).casefold()
        numbered = all(re.fullmatch(r"\d+", entry[0][0]) for entry in cells_with_boxes[1:])
        if ordinal in {"序号", "编号", "序", "no", "itemno", "#"} and numbered and all(headings):
            return [rows[0], TableRow(_line(["---"] * width), None), *rows[1:]], bounds

    # A form may start with a data row or continue from another page. A
    # neutral Markdown header preserves every original row as a data row.
    if len(rows) > len(cells_with_boxes) and len(cells_with_boxes) >= 2:
        top, labels = (entry[0] for entry in cells_with_boxes[:2])
        if top[0] and top[1] and not any(top[2:]) and not labels[0] and all(labels[1:]):
            header = _line([top[0], *labels[1:]])
            return [TableRow(header, None), TableRow(_line(["---"] * width), None), *rows], bounds
    header = _line(_specification_header(cells_with_boxes, glyphs, height, cell_text)
                   or [f"列 {i + 1}" for i in range(width)])
    separator = _line(["---"] * width)
    return [TableRow(header, None), TableRow(separator, None), *rows], bounds
