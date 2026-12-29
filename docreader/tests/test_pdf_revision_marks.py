import io

import pytest
from pypdf import PdfWriter
from pypdf.generic import DecodedStreamObject, DictionaryObject, NameObject

from docreader.parser.parse_manifest import finalize_parse_manifest
from docreader.parser.pdf_parser import PDFParser


@pytest.mark.parametrize("line_y, flagged", [(125, True), (119, False), (150, False)])
def test_vector_marks_distinguish_strikeouts_from_underlines(line_y, flagged):
    pdf = PdfWriter()
    page = pdf.add_blank_page(width=300, height=300)
    page[NameObject("/Resources")] = DictionaryObject({
        NameObject("/Font"): DictionaryObject({
            NameObject("/F1"): DictionaryObject({
                NameObject("/Type"): NameObject("/Font"),
                NameObject("/Subtype"): NameObject("/Type1"),
                NameObject("/BaseFont"): NameObject("/Helvetica"),
            }),
        }),
    })
    stream = DecodedStreamObject()
    stream.set_data((
        "BT /F1 20 Tf 0.7 0 0 rg 60 120 Td (Prior clause) Tj ET\n"
        f"0.7 0 0 rg 60 {line_y} 90 0.5 re f\n"
        "BT /F1 12 Tf 0 0 0 rg 50 160 Td (The revised clause is separate.) Tj ET\n"
    ).encode())
    page[NameObject("/Contents")] = pdf._add_object(stream)
    output = io.BytesIO()
    pdf.write(output)

    document = PDFParser(file_name="fixture.pdf").parse_into_text(output.getvalue())
    finalize_parse_manifest(document, file_type="pdf")
    marks = [issue for issue in document.parse_manifest.report.issues
             if issue.code == "pdf_vector_revision_marks"]
    assert bool(marks) is flagged
    assert "Prior clause" in document.content
    if flagged:
        assert marks[0].details["candidates"][0]["text"] == "Prior clause"
