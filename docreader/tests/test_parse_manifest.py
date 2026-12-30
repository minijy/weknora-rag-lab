import json

from docreader.models.document import Document
from docreader.parser.parse_manifest import finalize_parse_manifest


def test_manifest_routes_regions_and_never_silently_completes_images():
    content = """# 判决书

第一条 被告应当付款。

| 项目 | 金额 |
| --- | --- |
| 本金 | 100 |

![印章](images/seal.png)
"""
    doc = Document(
        content=content,
        images={"images/seal.png": "/tmp/seal.png"},
        source_blocks=[
            {"start": 0, "end": len(content), "locator": {"type": "pdf", "page": 1}}
        ],
    )

    finalize_parse_manifest(doc, file_name="case.pdf", file_type="pdf")

    manifest = doc.parse_manifest
    assert manifest is not None
    assert {b.kind for b in manifest.blocks} >= {"heading", "legal_clause", "table", "image"}
    image = next(b for b in manifest.blocks if b.kind == "image")
    assert image.status == "pending"
    assert image.route == "multimodal_classifier"
    assert image.locator["page"] == 1
    assert manifest.report.status == "partial"
    assert manifest.report.unresolved_blocks == 1
    assert manifest.report.completeness < 1


def test_empty_document_is_a_failed_report():
    doc = Document(content="")
    finalize_parse_manifest(doc, file_name="empty.txt", file_type="txt")
    assert doc.parse_manifest is not None
    assert doc.parse_manifest.report.status == "failed"
    assert doc.parse_manifest.report.issues[0].code == "empty_document"


def test_image_and_formula_are_split_out_of_mixed_prose():
    doc = Document(content="证据如下 ![票据](bill.png)，金额为 $x+1$ 元。")
    finalize_parse_manifest(doc)
    kinds = [block.kind for block in doc.parse_manifest.blocks]
    assert kinds == ["text", "image", "text", "formula", "text"]
    assert doc.parse_manifest.report.unresolved_blocks == 1


def test_currency_amounts_do_not_split_ocr_prose_into_formula_blocks():
    content = "The book can be redeemed for $2.86 and $3.31 worth of merchandise."
    doc = Document(content=content)
    finalize_parse_manifest(doc)
    assert [(b.kind, b.start, b.end) for b in doc.parse_manifest.blocks] == [
        ("text", 0, len(content)),
    ]

    content += " The associated equation is $2x+1$."
    doc = Document(content=content)
    finalize_parse_manifest(doc)
    assert [content[b.start:b.end] for b in doc.parse_manifest.blocks if b.kind == "formula"] == ["$2x+1$"]


def test_alternate_ocr_readings_require_review_and_keep_original_text():
    content = "Original line.\n\nAnother line."
    candidate = {"text": "Candidate reading", "bbox": [0.1, 0.2, 0.4, 0.3], "model_score": 0.95}
    doc = Document(
        content=content,
        metadata={"pdf_local_ocr_pages": json.dumps({
            "2": {"status": "transcribed", "review_candidates": [candidate]},
        })},
        source_blocks=[{"start": 0, "end": len(content), "locator": {"type": "pdf", "page": 2}}],
    )

    finalize_parse_manifest(doc)

    assert doc.content == content
    assert doc.parse_manifest.report.status == "manual_review"
    issues = doc.parse_manifest.report.issues
    assert len(issues) == 1
    assert issues[0].code == "pdf_local_ocr_colored_ink"
    assert issues[0].details["candidates"] == [candidate]
    assert doc.parse_manifest.blocks[0].locator["page"] == 2


def test_figure_ocr_keeps_transcription_in_review_with_original_page_box(monkeypatch):
    from docreader.parser import pdf_local_ocr

    def fake_recognize(jpeg, *, check_colored_ink):
        assert not check_colored_ink
        return "Figure caption", {"status": "transcribed", "line_count": 1}, [
            {"start": 0, "end": 14, "locator": {"bbox": [0, 0, 0.5, 0.5]}},
        ]

    monkeypatch.setattr(pdf_local_ocr, "recognize_page", fake_recognize)
    box = [0.25, 0.5, 0.75, 1]
    reading = pdf_local_ocr.recognize_figure(b"image", box)
    content = "Existing prose\n\n![Chart](images/chart.jpg)"
    doc = Document(
        content=content,
        metadata={"pdf_local_figure_ocr": json.dumps({"images/chart.jpg": reading})},
        source_blocks=[{"start": content.index("!["), "end": len(content),
                        "locator": {"type": "pdf", "page": 7, "bbox": box}}],
    )
    finalize_parse_manifest(doc)
    block = doc.parse_manifest.blocks[-1]
    assert doc.content == content
    assert block.status == "manual_review"
    assert block.locator["page"] == 7
    issue = next(issue for issue in block.issues if issue.code == "pdf_figure_ocr_candidates")
    assert issue.details["candidates"] == [{"text": "Figure caption", "bbox": [0.25, 0.5, 0.5, 0.75]}]


def test_vector_strikeouts_require_review_even_when_pdf_text_is_complete():
    doc = Document(
        content="Original proposed and revised provisions.",
        metadata={"pdf_revision_pages": json.dumps({
            "5": {"count": 1, "candidates": [{"text": "proposed", "bbox": [0.2, 0.2, 0.5, 0.3]}]}
        })},
    )
    finalize_parse_manifest(doc)
    assert doc.content == "Original proposed and revised provisions."
    issue = doc.parse_manifest.report.issues[0]
    assert doc.parse_manifest.report.status == "manual_review"
    assert issue.code == "pdf_vector_revision_marks"
    assert issue.details["candidates"][0]["text"] == "proposed"
    assert doc.parse_manifest.blocks[-1].locator["page"] == 5


def test_docx_unresolved_changes_record_adopted_and_deleted_text_separately():
    from io import BytesIO
    from zipfile import ZipFile

    word_xml = """<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">
      <w:body>
        <w:p><w:r><w:t>Payment term</w:t></w:r></w:p>
        <w:p>
          <w:del w:id="1"><w:r><w:delText>60 days</w:delText></w:r></w:del>
          <w:ins w:id="2"><w:r><w:t>30 days</w:t></w:r></w:ins>
        </w:p>
      </w:body>
    </w:document>"""
    archive = BytesIO()
    with ZipFile(archive, "w") as docx:
        docx.writestr("word/document.xml", word_xml)
    doc = Document(content="Payment term: 30 days")
    for _ in range(2):
        finalize_parse_manifest(doc, file_type="docx", source_content=archive.getvalue())
    assert doc.content == "Payment term: 30 days"
    assert doc.parse_manifest.report.status == "manual_review"
    changes = [block for block in doc.parse_manifest.blocks if block.route == "docx.tracked_revision"]
    assert len(changes) == 2
    assert [block.issues[0].details["text"] for block in changes] == ["60 days", "30 days"]
    assert [block.issues[0].details["kind"] for block in changes] == ["deletion", "insertion"]
    assert all(block.locator == {"type": "docx", "block": 2, "mapping": "exact"} for block in changes)


def test_docx_manifest_reports_additional_revisions_beyond_display_limit():
    from io import BytesIO
    from zipfile import ZipFile

    changes = "".join(
        f'<w:ins w:id="{i}"><w:r><w:t>item {i}</w:t></w:r></w:ins>'
        for i in range(65)
    )
    xml = (
        '<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">'
        f"<w:body><w:p>{changes}</w:p></w:body></w:document>"
    )
    archive = BytesIO()
    with ZipFile(archive, "w") as docx:
        docx.writestr("word/document.xml", xml)
    doc = Document(content="Revised text")
    finalize_parse_manifest(doc, file_type="docx", source_content=archive.getvalue())
    issues = doc.parse_manifest.report.issues
    assert doc.parse_manifest.report.status == "manual_review"
    assert len(issues) == 64
    assert issues[0].details["more_revisions"] is True
    assert issues[-1].details["text"] == "item 63"


def test_single_character_paragraph_does_not_consume_next_page_heading():
    text = '署名\n\n2\n\nSCHEDULE\n\n正文'
    start = text.index('SCHEDULE')
    doc = Document(content=text, source_blocks=[
        {'start':4,'end':5,'locator':{'type':'pdf','page':2,'bbox':[.45,.95,.55,.97]}},
        {'start':start,'end':start+8,'locator':{'type':'pdf','page':3,'bbox':[.4,.1,.6,.12]}},
    ])
    finalize_parse_manifest(doc, file_type='pdf')
    blocks = doc.parse_manifest.blocks
    texts = [text[b.start:b.end] for b in blocks]
    assert texts == ['署名','2','SCHEDULE','正文']
    assert blocks[1].locator['page'] == 2
    assert blocks[2].locator['page'] == 3


def test_pdf_single_newline_page_uses_native_regions_not_largest_overlap():
    text = 'ENERGY\nA first paragraph.\nA lower paragraph.'
    a, b = text.index('A first'), text.index('A lower')
    doc = Document(content=text, source_blocks=[
        {'start':0,'end':a,'locator':{'type':'pdf','page':1,'bbox':[.3,.1,.7,.13]}},
        {'start':a,'end':b,'locator':{'type':'pdf','page':1,'bbox':[.1,.3,.8,.35]},
         'attributes':{'display_runs':[{'start':0,'end':len('A first paragraph.'),'bbox':[.1,.3,.8,.35]}]}},
        {'start':b,'end':len(text),'locator':{'type':'pdf','page':1,'bbox':[.1,.7,.8,.75]}},
    ])
    finalize_parse_manifest(doc, file_type='pdf')
    blocks = doc.parse_manifest.blocks
    assert [text[x.start:x.end] for x in blocks] == ['ENERGY','A first paragraph.','A lower paragraph.']
    assert [x.locator['bbox'][1] for x in blocks] == [.1,.3,.7]
    assert blocks[1].attributes['display_runs'][0]['end'] == len('A first paragraph.')
    assert doc.content == text


def test_pdf_native_region_boundaries_preserve_tables_and_unmapped_text():
    text = '| Name | Value |\n| --- | --- |\n| Fee | 5 |\n\nUnmapped words\nMapped words'
    at = text.index('Mapped words')
    doc = Document(content=text, source_blocks=[
        {'start':0,'end':16,'locator':{'type':'pdf','page':1,'bbox':[.1,.1,.8,.2]}},
        {'start':at,'end':len(text),'locator':{'type':'pdf','page':1,'bbox':[.1,.7,.8,.8]}},
    ])
    finalize_parse_manifest(doc,file_type='pdf')
    table, unmapped, mapped = doc.parse_manifest.blocks
    assert table.kind == 'table'
    assert text[unmapped.start:unmapped.end] == 'Unmapped words'
    assert 'bbox' not in unmapped.locator
    assert text[mapped.start:mapped.end] == 'Mapped words'
    assert mapped.locator['bbox'][1] == .7
