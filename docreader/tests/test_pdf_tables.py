import io

import pytest

from pypdf import PdfWriter
from pypdf.generic import DecodedStreamObject, DictionaryObject, NameObject

from docreader.parser.pdf_parser import PDFParser


@pytest.mark.parametrize("highlighted", [False, True])
@pytest.mark.parametrize("numbered", [False, True])
def test_native_ruled_pdf_preserves_table_rows_and_source_boxes(highlighted, numbered):
    pdf = PdfWriter()
    page = pdf.add_blank_page(width=300, height=300)
    font = DictionaryObject({
        NameObject("/Type"): NameObject("/Font"),
        NameObject("/Subtype"): NameObject("/Type1"),
        NameObject("/BaseFont"): NameObject("/Helvetica"),
    })
    page[NameObject("/Resources")] = DictionaryObject({
        NameObject("/Font"): DictionaryObject({NameObject("/F1"): font}),
    })
    grid = " ".join(
        [f"{x} 100 m {x} 220 l S" for x in (30, 150, 270)]
        + [f"30 {y} m 270 {y} l S" for y in (100, 140, 180, 220)]
    )
    labels = [
        (40, 260, "Follow-up form"),
        (40, 200, "Field"), (160, 200, "Value"),
        (40, 160, "Smoking history"), (160, 160, "Recorded"),
        (40, 120, "Next visit"), (160, 120, "Two weeks"),
        (40, 65, "Instructions below the form"),
    ]
    stream = DecodedStreamObject()
    if numbered:
        labels[1] = (40, 200, "No.")
        labels[3] = (40, 160, "1")
        labels[5] = (40, 120, "2")
    highlights = "q 1 1 0 rg 155 143 52 15 re f 207 143 52 15 re f 155 158 52 15 re f 207 158 52 15 re f Q\n" if highlighted else ""
    stream.set_data((grid + "\n" + highlights + "\n".join(
        f"BT /F1 12 Tf {x} {y} Td ({text}) Tj ET" for x, y, text in labels
    )).encode())
    page[NameObject("/Contents")] = pdf._add_object(stream)
    output = io.BytesIO()
    pdf.write(output)

    document = PDFParser(file_name="follow-up.pdf").parse_into_text(output.getvalue())
    assert document.metadata["pdf_ruled_table_count"] == 1
    assert document.metadata["pdf_ruled_table_row_count"] == 3
    header = "| No. | Value |" if numbered else "| Field | Value |"
    last_row = "| 2 | Two weeks |" if numbered else "| Next visit | Two weeks |"
    assert document.content.index("Follow-up form") < document.content.index(header)
    assert document.content.index(last_row) < document.content.index("Instructions below")
    if numbered:
        assert "| 列 1 |" not in document.content
    else:
        assert document.content.count("Smoking history") == 1
    row = next(block for block in document.source_blocks
               if document.content[block["start"]:block["end"]] == last_row)
    assert row["locator"]["page"] == 1
    assert len(row["locator"]["bbox"]) == 4


def test_ruled_table_keeps_explicit_spaces_and_ignores_unassigned_whitespace():
    from types import SimpleNamespace
    from docreader.parser.pdf_tables import render_table

    table = SimpleNamespace(
        bbox=(0, 0, 22, 20), columns=[None, None],
        rows=[
            SimpleNamespace(bbox=(0, 0, 22, 10), cells=[(0, 0, 10, 10), (12, 0, 22, 10)]),
            SimpleNamespace(bbox=(0, 10, 22, 20), cells=[(0, 10, 10, 20), (12, 10, 22, 20)]),
        ],
    )
    glyphs = [
        dict(ch=ch, x0=x, x1=x+0.9, y0=y, y1=y+0.9)
        for x, y, ch in [(0, 15, "A"), (1, 15, " "), (2, 15, "B"), (12, 15, "1"),
                         (11, 15, " "), (0, 5, "C"), (12, 5, "2")]
    ]
    rows, _ = render_table(table, 20, glyphs, lambda chars: "".join(g["ch"] for g in chars))
    assert [row.text for row in rows][-2:] == ["| A B | 1 |", "| C | 2 |"]


def test_pdf_purchase_order_keeps_each_address_and_its_locator():
    pdf = PdfWriter()
    page = pdf.add_blank_page(width=600, height=500)
    page[NameObject("/Resources")] = DictionaryObject({
        NameObject("/Font"): DictionaryObject({
            NameObject("/F1"): DictionaryObject({
                NameObject("/Type"): NameObject("/Font"),
                NameObject("/Subtype"): NameObject("/Type1"),
                NameObject("/BaseFont"): NameObject("/Helvetica"),
            })
        }),
    })
    labels = [
        (30, 456, "Purchase Order"),
        (30, 424, "PO Number:"), (121, 424, "PO-123"),
        (30, 402, "Order Date:"), (121, 402, "2026-10-18"),
        (30, 370, "Ship To:"), (309, 370, "Bill To:"),
        (30, 355, "North Warehouse"), (309, 355, "Accounting Office"),
        (30, 340, "18 River Street"), (309, 340, "42 Market Road"),
        (30, 325, "Seattle WA 98101"), (309, 325, "Boston MA 02111"),
        (30, 306, "Ship To VAT ID: 00123"),
        (30, 283, "Quantity"), (309, 283, "Tax"),
        (30, 266, "50"), (309, 266, "8.00"),
    ]
    stream = DecodedStreamObject()
    stream.set_data("\n".join(
        f"BT /F1 12 Tf {x} {y} Td ({text}) Tj ET" for x, y, text in labels
    ).encode())
    page[NameObject("/Contents")] = pdf._add_object(stream)
    output = io.BytesIO()
    pdf.write(output)
    document = PDFParser(file_name="purchase-order.pdf").parse_into_text(output.getvalue())

    fields = {
        document.content[block["start"]:block["end"]]: block["locator"]
        for block in document.source_blocks if block["locator"].get("bbox")
    }
    ship = fields["Ship To: North Warehouse; 18 River Street; Seattle WA 98101"]
    bill = fields["Bill To: Accounting Office; 42 Market Road; Boston MA 02111"]
    assert ship["page"] == bill["page"] == 1
    assert ship["bbox"][2] < bill["bbox"][0]
    assert "Ship To: VAT ID" not in document.content
    assert "Purchase Order Number: PO-123" in fields
    assert "Order Date: 2026-10-18" in fields
