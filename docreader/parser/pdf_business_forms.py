"""Conservative key/value extraction from the visible text of business forms."""

import re
from dataclasses import dataclass

from docreader.parser.source_locator import PageGeometry

BBox = tuple[float, float, float, float]


@dataclass(frozen=True)
class FormField:
    key: str
    value: str
    bbox: BBox


_ADDRESS = {
    "ship to": "Ship To",
    "shipping address": "Ship To",
    "delivery address": "Ship To",
    "bill to": "Bill To",
    "billing address": "Bill To",
    "invoicee": "Bill To",
    "sold to": "Sold To",
    "consignee": "Consignee",
    "shipper/exporter": "Shipper / Exporter",
    "ship from": "Ship From",
    "remit to": "Remit To",
}
_DUTCH_DATE = re.compile(
    r"\d{1,2}\s+(?:januari|februari|maart|april|mei|juni|juli|augustus|september|oktober|november|december)\s+\d{4}",
    re.IGNORECASE,
)
_DATE = re.compile(
    r"(?:\d{1,4}[./-]){2}\d{1,4}|"
    r"(?:Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sep|Oct|Nov|Dec)[a-z]*\s+\d{1,2},\s*\d{4}",
    re.IGNORECASE,
)
_IDENTIFIER = re.compile(r"#?\s*(?=[\w./-]*\d)[\w./-]{2,40}")
_AMOUNT = re.compile(r"(?:[A-Z]{3}\s+)?[$€£]?\s*-?\d[\d,.]*(?:\s+[A-Z]{3})?")
_SCALARS = {
    "invoice number": ("Invoice Number", _IDENTIFIER),
    "invoice no": ("Invoice Number", _IDENTIFIER),
    "invoice #": ("Invoice Number", _IDENTIFIER),
    "invoice date": ("Invoice Date", _DATE),
    "factuurnummer": ("Invoice Number", _IDENTIFIER),
    "factuurdatum": ("Invoice Date", _DUTCH_DATE),
    "ordernummer": ("Order ID", _IDENTIFIER),
    "bestelnummer": ("Order ID", _IDENTIFIER),
    "orderdatum": ("Order Date", _DUTCH_DATE),
    "besteldatum": ("Order Date", _DUTCH_DATE),
    "vervaldatum": ("Due Date", _DUTCH_DATE),
    "te betalen": ("Amount Due", _AMOUNT),
    "date ordered": ("Order Date", _DATE),
    "order date": ("Order Date", _DATE),
    "date of po": ("Order Date", _DATE),
    "due date": ("Due Date", _DATE),
    "purchase order number": ("Purchase Order Number", _IDENTIFIER),
    "purchase order #": ("Purchase Order Number", _IDENTIFIER),
    "purchase order no": ("Purchase Order Number", _IDENTIFIER),
    "purchase order id": ("Purchase Order Number", _IDENTIFIER),
    "order id": ("Order ID", _IDENTIFIER),
    "po number": ("Purchase Order Number", _IDENTIFIER),
    "p.o.#": ("Purchase Order Number", _IDENTIFIER),
    "currency code": ("Currency", re.compile(r"[A-Z]{3}")),
    "invoice total": ("Invoice Total", _AMOUNT),
    "total invoice value": ("Invoice Total", _AMOUNT),
    "total po amount": ("Purchase Order Total", _AMOUNT),
    "amount due": ("Amount Due", _AMOUNT),
    "balance due": ("Amount Due", _AMOUNT),
}
_LABELS = sorted(_ADDRESS.keys() | _SCALARS.keys() | {
    "payment terms", "freight terms", "ship via", "buyer", "vendor", "supplier",
    "quantity", "description", "item/description", "subtotal", "tax",
    "id", "trading name", "phone", "vat id",
}, key=len, reverse=True)
_LABEL = re.compile(
    r"^(?P<label>" + "|".join(re.escape(label) for label in _LABELS)
    + r")(?:\s*[.:]\s*|\s+|$)(?P<value>.*)$", re.IGNORECASE,
)
_INVOICE_TITLE = re.compile(r"^invoice\s+(?P<value>#?\s*(?:[A-Z]+[/_-])?[\w./-]*\d[\w./-]*)$", re.IGNORECASE)
_COMPACT_INVOICE_TITLE = re.compile(r"^(?i:invoice)(?P<value>[A-Z]+[/_-]\d[\w./-]*)$")
_BUSINESS_FORM = re.compile(
    r"\b(?:purchase\s+order\b|commercial\s+invoice\b|invoice\s+(?:no|number|date)\b|invoice\s*#)"
    r"|(?m:^\s*invoice\s+[A-Z]+[/_-]\d)|\bfactuurnummer\b",
    re.IGNORECASE,
)
_SECTION_STOP = re.compile(
    r"^(?:line[- /]sch|terms and conditions|general terms|instructions|authorized signature|"
    r"payment instructions|page\s+\d|total\b)", re.IGNORECASE,
)


def _merge(boxes):
    return (
        min(b[0] for b in boxes), min(b[1] for b in boxes),
        max(b[2] for b in boxes), max(b[3] for b in boxes),
    )


def is_business_form_candidate(text: str) -> bool:
    return _BUSINESS_FORM.search(text[:1800]) is not None


def _field_label(text: str):
    match = _LABEL.match(text)
    if match and match["label"].casefold() in _ADDRESS and match["value"]:
        # A role name also prefixes adjacent labels such as "Ship To VAT ID".
        # A nonempty address on the heading line needs an explicit delimiter.
        if not text[match.end("label"):].lstrip().startswith(":"):
            return None
    return match


def extract_business_fields(visual_rows: list[list[dict]], geometry: PageGeometry) -> list[FormField]:
    """Match label and value segments in their own visual column."""
    labels = {}
    fields = []
    for row_index, row in enumerate(visual_rows):
        for column_index, segment in enumerate(row):
            text = segment["text"].strip()
            if match := _field_label(text):
                labels[row_index, column_index] = match
            elif row_index < 20 and (title := _INVOICE_TITLE.fullmatch(text) or _COMPACT_INVOICE_TITLE.fullmatch(text)):
                fields.append(FormField("Invoice Number", title["value"], tuple(geometry.bbox(segment["bbox"]))))
            elif row_index < 12 and text.casefold() == "invoice" and row_index + 1 < len(visual_rows):
                box = segment["bbox"]
                for below in visual_rows[row_index + 1]:
                    value = below["text"].strip()
                    bx = below["bbox"]
                    if (value.startswith("#") and _IDENTIFIER.fullmatch(value)
                            and abs(bx[0] - box[0]) <= 12 and 0 < box[3] - bx[3] <= 38):
                        fields.append(FormField("Invoice Number", value[1:].strip(), tuple(geometry.bbox(_merge([box, bx])))))
    address_count = sum(m["label"].casefold() in _ADDRESS for m in labels.values())
    scalar_count = sum(m["label"].casefold() in _SCALARS for m in labels.values())
    if address_count < 2 and scalar_count + len(fields) < 2:
        return []
    for (row_index, column_index), match in labels.items():
        alias = match["label"].casefold()
        segment = visual_rows[row_index][column_index]
        box = segment["bbox"]
        initial = match["value"].strip()
        if alias in _ADDRESS:
            if initial and re.fullmatch(r"[\d\s-]+", initial):
                continue
            # Other labels sharing this baseline and nearby address headings
            # establish explicit column boundaries.
            neighbor_x = [
                visual_rows[r][c]["bbox"][0] for r, c in labels
                if abs(visual_rows[r][c]["bbox"][3] - box[3]) <= 20
                and visual_rows[r][c]["bbox"][0] > box[2] + 8
            ]
            right = min(neighbor_x, default=box[0] + 245) - 3
            values = [initial] if _visible_value(initial) else []
            boxes = [box]
            last_top = box[3]
            for row in visual_rows[row_index + 1:row_index + 10]:
                candidates = [
                    part for part in row
                    if box[0] - 7 <= part["bbox"][0] <= min(right, box[0] + 64)
                    and part["bbox"][2] <= right + 6
                ]
                if not candidates:
                    continue
                part = candidates[0]
                value = part["text"].strip()
                if _LABEL.match(value) or _SECTION_STOP.match(value) or last_top - part["bbox"][3] > 23:
                    break
                if _visible_value(value):
                    values.append(value)
                    boxes.append(part["bbox"])
                    last_top = part["bbox"][3]
            # One short continuation line alone also matches unrelated
            # captions and field IDs. Require an inline value or address lines.
            if len(values) < 2 and not _visible_value(initial):
                continue
            key = _ADDRESS[alias]
            value = "; ".join(values)
        elif alias in _SCALARS:
            key, validator = _SCALARS[alias]
            choices = [(initial, box)] if initial else []
            if not initial:
                for c, adjacent in enumerate(visual_rows[row_index]):
                    max_gap = 220 if validator is _AMOUNT else 85
                    if c <= column_index or adjacent["bbox"][0] - box[2] > max_gap:
                        continue
                    if (row_index, c) in labels:
                        break
                    choices.append((adjacent["text"].strip(), adjacent["bbox"]))
                    break
                if row_index + 1 < len(visual_rows):
                    for below in visual_rows[row_index + 1]:
                        bx = below["bbox"]
                        if abs(bx[0] - box[0]) <= 16 and 0 < box[3] - bx[3] <= 22:
                            choices.append((below["text"].strip(), bx))
                            break
            valid = [(value, locator) for value, locator in choices if validator.fullmatch(value)]
            if len({value for value, _ in valid}) != 1:
                continue
            value, locator = valid[0]
            if validator is _IDENTIFIER:
                value = value.lstrip("#").strip()
            boxes = [box, locator]
        else:
            continue
        if value:
            fields.append(FormField(key, value, tuple(geometry.bbox(_merge(boxes)))))
    # The same label can be printed in several unrelated sections. Keep it
    # only if all independently detected instances agree.
    by_key: dict[str, list[FormField]] = {}
    for field in fields:
        by_key.setdefault(field.key, []).append(field)
    return [group[0] for group in by_key.values() if len({field.value for field in group}) == 1]


def _visible_value(value: str) -> bool:
    return bool(len(value) <= 160 and not value.startswith("(") and re.search(r"[\w]", value.replace("_", "")))
