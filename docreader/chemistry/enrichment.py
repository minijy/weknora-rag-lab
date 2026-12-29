"""Merge DECIMER.ai results into a parsed document and its audit manifest."""

from __future__ import annotations

import base64
import hashlib
import io
import logging
import mimetypes
import re
import time
from dataclasses import replace
from typing import Any, Iterable, Mapping, Optional

from docreader.chemistry.decimer import (
    DecimerClient,
    DecimerError,
    DecimerJob,
    DecimerResult,
    DecimerUpload,
)
from docreader.config import CONFIG, DocReaderConfig
from docreader.models.document import Document
from docreader.models.parse_manifest import ParseBlock, ParseIssue, rebuild_parse_report

logger = logging.getLogger(__name__)

_DIRECT_TYPES = {
    "pdf": "application/pdf",
    "png": "image/png",
    "jpg": "image/jpeg",
    "jpeg": "image/jpeg",
    "webp": "image/webp",
    "heic": "image/heic",
    "heif": "image/heif",
}


def enrich_document_with_decimer(
    document: Document,
    *,
    file_name: str,
    file_type: str,
    content: bytes,
    config: DocReaderConfig = CONFIG,
    client: Optional[DecimerClient] = None,
) -> Document:
    """Run optional chemical OCSR and append traceable structure blocks.

    DECIMER is fail-open for the ordinary parser: an outage does not discard
    legal text that was parsed successfully.  The failure is instead a
    retryable, machine-readable manifest block, making partial completion
    visible to the app and its reports.
    """
    if not config.decimer_enabled:
        return document
    uploads = tuple(_uploads(document, file_name, file_type, content))
    if not uploads:
        return document
    try:
        batches = _upload_batches(uploads, config.decimer_max_pages_per_job)
    except (DecimerError, ValueError) as error:
        _record_failure(document, error)
        if not config.decimer_fail_open:
            raise
        logger.warning("DECIMER input preparation failed for %s: %s", file_name, error)
        return document

    started = time.monotonic()
    owned_client = client is None
    active_client = client
    if owned_client:
        active_client = DecimerClient(
            config.decimer_base_url,
            connect_timeout=config.decimer_connect_timeout_seconds,
            request_timeout=config.decimer_request_timeout_seconds,
            total_timeout=config.decimer_total_timeout_seconds,
            poll_interval=config.decimer_poll_interval_seconds,
            max_retries=config.decimer_max_retries,
            max_crop_bytes=config.decimer_max_crop_bytes,
        )
    jobs: list[DecimerJob] = []
    failures = 0
    for batch_index, batch in enumerate(batches, start=1):
        remaining = config.decimer_total_timeout_seconds - (time.monotonic() - started)
        if remaining <= 0:
            error = DecimerError("decimer_timeout", "DECIMER document scan timed out", retryable=True)
            _record_failure(
                document,
                error,
                suffix=f"-{batch_index:04d}",
                details={
                    "batch_index": batch_index,
                    "batch_count": len(batches),
                    "unsubmitted_batches": len(batches) - batch_index + 1,
                },
            )
            failures += 1
            break
        try:
            if owned_client:
                active_client.total_timeout = remaining
            job = active_client.analyse(batch)
            jobs.append(job)
            _merge_job(
                document,
                job,
                batch,
                config.decimer_min_confidence,
            )
        except (DecimerError, ValueError) as error:
            _record_failure(
                document,
                error,
                suffix=f"-{batch_index:04d}",
                details={
                    "batch_index": batch_index,
                    "batch_count": len(batches),
                    "unsubmitted_batches": len(batches) - batch_index,
                },
            )
            failures += 1
            logger.warning(
                "DECIMER batch %d/%d failed for %s: %s",
                batch_index,
                len(batches),
                file_name,
                error,
            )
            if not config.decimer_fail_open:
                raise

    truncated = any(job.truncated or job.structures_dropped for job in jobs)
    document.metadata.update(
        {
            "decimer_job_ids": [job.id for job in jobs],
            "decimer_status": "partial" if failures or truncated else "done",
            "decimer_batches_total": len(batches),
            "decimer_batches_completed": len(jobs),
            "decimer_batches_failed": failures,
            "decimer_batches_unsubmitted": max(0, len(batches) - len(jobs) - failures),
            "decimer_structures_found": sum(job.structures_found for job in jobs),
            "decimer_structures_dropped": sum(job.structures_dropped for job in jobs),
            "decimer_truncated": truncated,
        }
    )
    return document


def _uploads(
    document: Document, file_name: str, file_type: str, content: bytes
) -> Iterable[DecimerUpload]:
    normalized = file_type.lower().lstrip(".")
    direct_type = _DIRECT_TYPES.get(normalized)
    if direct_type:
        yield DecimerUpload(
            name=file_name or f"document.{normalized}",
            data=content,
            content_type=direct_type,
            source_ref=file_name,
        )
        return

    # Office formats are not accepted by DECIMER, but their extracted figures
    # are.  Preserve image order so DECIMER pageIndex maps back to source_ref.
    image_ordinal = 0
    for ref, encoded in (document.images or {}).items():
        mime = mimetypes.guess_type(ref)[0] or ""
        if mime not in {"image/png", "image/jpeg", "image/webp", "image/heic", "image/heif"}:
            continue
        try:
            data = base64.b64decode(encoded, validate=True)
        except (ValueError, TypeError):
            logger.warning("Skipping invalid extracted image %s during DECIMER enrichment", ref)
            continue
        yield DecimerUpload(
            name=ref.rsplit("/", 1)[-1],
            data=data,
            content_type=mime,
            source_ref=ref,
            page_offset=image_ordinal,
        )
        image_ordinal += 1


def _upload_batches(
    uploads: tuple[DecimerUpload, ...], max_pages_per_job: int
) -> tuple[tuple[DecimerUpload, ...], ...]:
    """Split PDFs and extracted Office images below DECIMER's per-job cap.

    DECIMER counts each uploaded image as a page. A large PPTX can contain
    dozens of extracted figures; sending them in one request silently loses
    coverage at the service limit. PDF fragments retain their original page
    offset so returned page indexes still resolve to the source document.
    """
    page_limit = max(1, int(max_pages_per_job))
    expanded: list[DecimerUpload] = []
    for upload in uploads:
        if upload.content_type != "application/pdf":
            expanded.append(upload)
            continue
        try:
            from pypdf import PdfReader, PdfWriter

            reader = PdfReader(io.BytesIO(upload.data), strict=False)
            if reader.is_encrypted:
                raise DecimerError(
                    "decimer_encrypted_pdf",
                    "Encrypted PDFs cannot be sent to DECIMER",
                )
            page_count = len(reader.pages)
            if page_count <= page_limit:
                expanded.append(upload)
                continue
            stem = upload.name.rsplit(".", 1)[0]
            for start in range(0, page_count, page_limit):
                writer = PdfWriter()
                stop = min(page_count, start + page_limit)
                for page_index in range(start, stop):
                    writer.add_page(reader.pages[page_index])
                output = io.BytesIO()
                writer.write(output)
                expanded.append(
                    DecimerUpload(
                        name=f"{stem}.pages-{start + 1}-{stop}.pdf",
                        data=output.getvalue(),
                        content_type=upload.content_type,
                        source_ref=upload.source_ref,
                        page_offset=upload.page_offset + start,
                    )
                )
        except DecimerError:
            raise
        except Exception as error:
            raise DecimerError(
                "decimer_pdf_prepare_failed",
                "PDF could not be split into DECIMER-sized jobs",
            ) from error

    return tuple(
        tuple(expanded[start : start + page_limit])
        for start in range(0, len(expanded), page_limit)
    )


def _merge_job(
    document: Document,
    job: DecimerJob,
    uploads: tuple[DecimerUpload, ...],
    min_confidence: float,
) -> None:
    manifest = document.parse_manifest
    if manifest is None:
        raise RuntimeError("parse manifest must be initialized before DECIMER enrichment")

    scan_issues: list[ParseIssue] = []
    scan_status = "completed"
    if job.truncated or job.structures_dropped:
        scan_status = "manual_review"
        scan_issues.append(
            ParseIssue(
                code="decimer_truncated",
                message="DECIMER limits omitted pages or detected structures",
                retryable=False,
                details={
                    "pages": job.pages,
                    "pages_processed": job.pages_processed,
                    "structures_dropped": job.structures_dropped,
                },
            )
        )
    scan_id = f"chemical-scan-{job.id[:12]}"
    for issue in scan_issues:
        issue.block_id = scan_id
    manifest.blocks.append(
        ParseBlock(
            id=scan_id,
            kind="chemical_scan",
            start=len(document.content),
            end=len(document.content),
            status=scan_status,
            route="decimer.ai",
            attributes={
                "job_id": job.id,
                "pages": job.pages,
                "pages_processed": job.pages_processed,
                "structures_found": job.structures_found,
                "structures_dropped": job.structures_dropped,
                "stages": list(job.stages),
                "warnings": list(job.warnings),
            },
            issues=scan_issues,
        )
    )

    for result in job.results:
        source_page, source_ref = _source_location(result, uploads)
        _append_result(
            document,
            job.id,
            replace(result, page_index=source_page),
            source_ref,
            min_confidence,
            warnings=_warnings_for_result(job.warnings, result.index),
        )
    rebuild_parse_report(manifest)


def _append_result(
    document: Document,
    job_id: str,
    result: DecimerResult,
    source_ref: str,
    min_confidence: float,
    *,
    warnings: tuple[Mapping[str, Any], ...] = (),
) -> None:
    crop_ref = f"images/chemical/{job_id[:12]}-{result.index:04d}.png"
    document.images[crop_ref] = base64.b64encode(result.crop).decode("ascii")

    status, issues = _quality(result, min_confidence, warnings=warnings)
    start = len(document.content)
    # Never put an unverified molecular identity into RAG text.  The raw
    # prediction remains in the manifest for Ketcher/manual review.
    markdown = _result_markdown(
        result, crop_ref, include_structure_text=status == "completed"
    )
    separator = "\n\n" if document.content else ""
    document.content += separator + markdown
    start += len(separator)
    end = len(document.content)

    block_id = f"chemical-{job_id[:12]}-{result.index:04d}"
    for issue in issues:
        issue.block_id = block_id
    locator = {
        "type": "chemical_structure",
        "page": result.page_index + 1,
        "pixel_bbox": list(result.bbox),
    }
    if source_ref:
        locator["source_ref"] = source_ref
    attributes = {
        "decimer_job_id": job_id,
        "decimer_result_index": result.index,
        "crop_reference": crop_ref,
        "smiles": result.smiles,
        "inchikey": result.inchikey,
        "molfile": result.molfile,
        "valid": result.valid,
        "valid_by": result.valid_by,
        "is_structure": result.is_structure,
        "confidence": result.confidence,
        "incomplete": result.incomplete,
        "name": result.name,
        "name_tier": result.name_tier,
        "name_verified": result.name_verified,
        "crop_sha256": hashlib.sha256(result.crop).hexdigest(),
        "warnings": list(warnings),
    }
    document.parse_manifest.blocks.append(
        ParseBlock(
            id=block_id,
            kind="chemical_structure",
            start=start,
            end=end,
            text=markdown,
            status=status,
            route="decimer.ai/ocsr",
            locator=locator,
            attributes=attributes,
            issues=issues,
        )
    )


def _source_location(
    result: DecimerResult, uploads: tuple[DecimerUpload, ...]
) -> tuple[int, str]:
    """Map a batch-local DECIMER page index to the original source page/image."""
    if len(uploads) == 1 and uploads[0].content_type == "application/pdf":
        upload = uploads[0]
        return upload.page_offset + result.page_index, upload.source_ref
    if 0 <= result.page_index < len(uploads):
        upload = uploads[result.page_index]
        return upload.page_offset, upload.source_ref
    return result.page_index, ""


def _quality(
    result: DecimerResult,
    min_confidence: float,
    *,
    warnings: tuple[Mapping[str, Any], ...] = (),
) -> tuple[str, list[ParseIssue]]:
    issues: list[ParseIssue] = []
    if result.incomplete:
        issues.append(
            ParseIssue(
                code="chemical_ocsr_incomplete",
                message="OCSR stopped before the structure was complete",
            )
        )
    if result.is_structure is not True:
        issues.append(
            ParseIssue(
                code="chemical_classification_uncertain",
                message="The classifier did not confirm a chemical structure",
                retryable=result.is_structure is None,
            )
        )
    if not result.valid or result.valid_by != "rdkit":
        issues.append(
            ParseIssue(
                code="chemical_validation_failed",
                message="RDKit did not validate the recognised structure",
            )
        )
    if result.confidence < min_confidence:
        issues.append(
            ParseIssue(
                code="chemical_low_confidence",
                message="OCSR confidence is below the configured review threshold",
                details={"score": result.confidence, "threshold": min_confidence},
            )
        )
    for warning in warnings:
        code = str(warning.get("code", ""))
        if code == "fragments_trimmed":
            issues.append(
                ParseIssue(
                    code="chemical_fragments_trimmed",
                    message=(
                        "DECIMER discarded one or more predicted fragments; "
                        "the remaining structure may be incomplete"
                    ),
                    details={"decimer_warning": dict(warning)},
                )
            )
        else:
            issues.append(
                ParseIssue(
                    code="chemical_ocsr_warning",
                    message="DECIMER reported a warning for this structure",
                    details={"decimer_warning": dict(warning)},
                )
            )
    return ("manual_review", issues) if issues else ("completed", [])


def _warnings_for_result(
    warnings: tuple[Mapping[str, Any], ...], result_index: int
) -> tuple[Mapping[str, Any], ...]:
    """Associate per-structure DECIMER warnings with the result they qualify.

    The Job API currently embeds the 1-based structure number in the warning
    message instead of exposing a result index. Unknown/global warnings are
    conservatively attached to every result so they cannot silently certify a
    possibly degraded prediction.
    """
    selected = []
    structure_number = result_index + 1
    for warning in warnings:
        message = str(warning.get("message", ""))
        match = re.search(r"\bStructure\s+(\d+)\b", message, flags=re.IGNORECASE)
        if match is None or int(match.group(1)) == structure_number:
            selected.append(dict(warning))
    return tuple(selected)


def _result_markdown(
    result: DecimerResult, crop_ref: str, *, include_structure_text: bool
) -> str:
    lines = [
        f"### Chemical structure {result.index + 1}",
        "",
        f"![Chemical structure {result.index + 1}]({crop_ref})",
    ]
    if not include_structure_text:
        lines.extend(["", "- Review status: manual review required"])
        return "\n".join(lines)
    if result.name:
        lines.extend(["", f"- Name: {_inline(result.name)}"])
    if result.smiles:
        lines.extend(["", f"- SMILES: {_inline(result.smiles)}"])
    if result.inchikey:
        lines.extend(["", f"- InChIKey: {_inline(result.inchikey)}"])
    lines.extend(["", f"- OCSR confidence: {result.confidence:.4f}"])
    return "\n".join(lines)


def _inline(value: str) -> str:
    return "`" + value.replace("`", "\\`").replace("\n", " ") + "`"


def _record_failure(
    document: Document,
    error: Exception,
    *,
    suffix: str = "",
    details: Optional[dict[str, Any]] = None,
) -> None:
    manifest = document.parse_manifest
    if manifest is None:
        raise RuntimeError("parse manifest must be initialized before DECIMER enrichment")
    code = error.code if isinstance(error, DecimerError) else "decimer_configuration_error"
    retryable = error.retryable if isinstance(error, DecimerError) else False
    block_id = f"chemical-scan-failed{suffix}"
    issue = ParseIssue(
        code=code,
        message=str(error),
        retryable=retryable,
        block_id=block_id,
        details=details or {},
    )
    manifest.blocks.append(
        ParseBlock(
            id=block_id,
            kind="chemical_scan",
            start=len(document.content),
            end=len(document.content),
            status="retryable" if retryable else "failed",
            route="decimer.ai",
            issues=[issue],
        )
    )
    rebuild_parse_report(manifest)
