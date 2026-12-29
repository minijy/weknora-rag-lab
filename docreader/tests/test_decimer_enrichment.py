from dataclasses import replace

from docreader.chemistry.decimer import DecimerError, DecimerJob, DecimerResult
from docreader.chemistry.enrichment import enrich_document_with_decimer
from docreader.config import CONFIG
from docreader.models.document import Document
from docreader.parser.parse_manifest import finalize_parse_manifest


PNG = b"\x89PNG\r\n\x1a\n" + b"crop"


class Client:
    def __init__(self, job=None, error=None):
        self.job = job
        self.error = error
        self.uploads = None

    def analyse(self, uploads):
        self.uploads = tuple(uploads)
        if self.error:
            raise self.error
        return self.job


def _job(confidence=0.98, valid=True):
    job_id = "b" * 32
    result = DecimerResult(
        index=0,
        page_index=0,
        bbox=(10, 20, 100, 120),
        smiles="CCO",
        inchikey="LFQSCWFLJHTTHZ-UHFFFAOYSA-N",
        molfile="mol",
        valid=valid,
        valid_by="rdkit" if valid else None,
        is_structure=True,
        confidence=confidence,
        incomplete=False,
        name="ethanol",
        name_tier="pin_verified",
        name_verified="opsin",
        crop_url=f"/api/jobs/{job_id}/media/crop-0.png",
        crop=PNG,
    )
    return DecimerJob(
        id=job_id,
        status="done",
        results=(result,),
        pages=1,
        pages_processed=1,
        structures_found=1,
        structures_dropped=0,
        truncated=False,
        warnings=(),
        stages=({"name": "check", "state": "done"},),
    )


def _config(**kwargs):
    return replace(
        CONFIG,
        decimer_enabled=True,
        decimer_base_url="http://decimer.internal:8090",
        **kwargs,
    )


def test_valid_structure_is_added_to_markdown_images_and_manifest():
    doc = Document(content="# Case")
    finalize_parse_manifest(doc, file_name="case.pdf", file_type="pdf")
    client = Client(job=_job())

    enrich_document_with_decimer(
        doc,
        file_name="case.pdf",
        file_type="pdf",
        content=b"%PDF",
        config=_config(),
        client=client,
    )

    assert client.uploads[0].content_type == "application/pdf"
    assert "SMILES: `CCO`" in doc.content
    assert len(doc.images) == 1
    chemical = next(b for b in doc.parse_manifest.blocks if b.kind == "chemical_structure")
    assert chemical.status == "completed"
    assert chemical.locator["pixel_bbox"] == [10, 20, 100, 120]
    assert chemical.attributes["molfile"] == "mol"
    assert doc.parse_manifest.report.status == "completed"


def test_low_confidence_structure_is_routed_to_manual_review():
    doc = Document(content="# Case")
    finalize_parse_manifest(doc)

    enrich_document_with_decimer(
        doc,
        file_name="case.pdf",
        file_type="pdf",
        content=b"%PDF",
        config=_config(decimer_min_confidence=0.85),
        client=Client(job=_job(confidence=0.4)),
    )

    chemical = next(b for b in doc.parse_manifest.blocks if b.kind == "chemical_structure")
    assert chemical.status == "manual_review"
    assert chemical.issues[0].code == "chemical_low_confidence"
    assert "SMILES: `CCO`" not in doc.content
    assert chemical.attributes["smiles"] == "CCO"
    assert doc.parse_manifest.report.status == "manual_review"


def test_incomplete_false_positive_and_trimmed_fragments_never_enter_rag_text():
    base = _job()
    actual_like_result = replace(
        base.results[0],
        smiles="CC",
        inchikey="OTMSDBZUPAUEDD-UHFFFAOYSA-N",
        is_structure=False,
        confidence=0.8929,
        incomplete=True,
    )
    job = replace(
        base,
        results=(actual_like_result,),
        warnings=(
            {
                "code": "fragments_trimmed",
                "message": "Structure 1: the prediction had several fragments. Only the first was kept.",
            },
        ),
    )
    doc = Document(content="GHB-related evidence")
    finalize_parse_manifest(doc)

    enrich_document_with_decimer(
        doc,
        file_name="evidence.png",
        file_type="png",
        content=b"image",
        config=_config(),
        client=Client(job=job),
    )

    chemical = next(b for b in doc.parse_manifest.blocks if b.kind == "chemical_structure")
    assert chemical.status == "manual_review"
    assert {issue.code for issue in chemical.issues} >= {
        "chemical_ocsr_incomplete",
        "chemical_classification_uncertain",
        "chemical_fragments_trimmed",
    }
    assert "SMILES: `CC`" not in doc.content
    assert chemical.attributes["smiles"] == "CC"
    assert chemical.attributes["warnings"][0]["code"] == "fragments_trimmed"
    assert doc.parse_manifest.report.status == "manual_review"


def test_service_failure_is_visible_but_does_not_discard_text():
    doc = Document(content="legal text")
    finalize_parse_manifest(doc)

    enrich_document_with_decimer(
        doc,
        file_name="case.pdf",
        file_type="pdf",
        content=b"%PDF",
        config=_config(decimer_fail_open=True),
        client=Client(
            error=DecimerError("decimer_timeout", "timed out", retryable=True)
        ),
    )

    assert doc.content == "legal text"
    failed = next(b for b in doc.parse_manifest.blocks if b.kind == "chemical_scan")
    assert failed.status == "retryable"
    assert doc.parse_manifest.report.status == "partial"
