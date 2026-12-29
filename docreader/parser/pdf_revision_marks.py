"""Flag likely vector revision marks for review without interpreting contract text."""

import ctypes


def _red_fill(raw, obj):
    channels = [ctypes.c_uint() for _ in range(4)]
    if not raw.FPDFPageObj_GetFillColor(obj.raw, *(ctypes.byref(c) for c in channels)):
        return None
    red, green, blue, alpha = (c.value for c in channels)
    if alpha >= 128 and red >= max(green, blue) + 30:
        return red, green, blue
    return None


def find_revision_marks(page, raw, geometry):
    objects, lines = [], []
    for obj in page.get_objects(filter=[raw.FPDF_PAGEOBJ_TEXT, raw.FPDF_PAGEOBJ_PATH]):
        color = _red_fill(raw, obj)
        if color is None:
            continue
        x0, y0, x1, y1 = obj.get_bounds()
        if obj.type == raw.FPDF_PAGEOBJ_TEXT and x1 > x0 and y1 > y0:
            objects.append((color, (x0, y0, x1, y1), obj))
        elif obj.type == raw.FPDF_PAGEOBJ_PATH and x1 - x0 >= 2 and 0 < y1 - y0 <= 1.6:
            lines.append((color, x0, x1, (y0 + y1) / 2))

    candidates = []
    for color, bounds, obj in objects:
        x0, y0, x1, y1 = bounds
        overlap = min(2, (x1 - x0) / 2)
        if any(fill == color and min(x1, end) - max(x0, start) >= overlap
               and 0.24 <= (center - y0) / (y1 - y0) <= 0.65
               for fill, start, end, center in lines):
            candidates.append((bounds, obj))
    if not candidates:
        return None

    matches = []
    textpage = page.get_textpage()
    try:
        for bounds, obj in candidates[:32]:
            size = raw.FPDFTextObj_GetText(obj.raw, textpage.raw, None, 0)
            if not 2 < size <= 16384:
                continue
            buffer = (ctypes.c_ushort * ((size + 1) // 2))()
            raw.FPDFTextObj_GetText(obj.raw, textpage.raw, buffer, size)
            text = bytes(buffer).decode("utf-16-le", errors="replace").rstrip("\x00").strip()
            if text:
                matches.append({"text": text[:180], "bbox": geometry.bbox(bounds)})
    finally:
        textpage.close()
    return {"count": len(candidates), "candidates": matches}
