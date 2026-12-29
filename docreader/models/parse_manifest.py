"""Stable, transport-neutral description of a document parsing attempt.

The manifest deliberately records unresolved regions as first-class data.  A
parser returning some text must not silently turn a table, formula or image
into a successful document.
"""

from datetime import datetime, timezone
from collections import Counter
from typing import Any, Dict, List, Literal, Optional

from pydantic import BaseModel, Field


BlockStatus = Literal[
    "completed", "pending", "retryable", "failed", "manual_review", "skipped"
]


class ParseIssue(BaseModel):
    code: str
    message: str
    retryable: bool = False
    block_id: Optional[str] = None
    details: Dict[str, Any] = Field(default_factory=dict)


class ParseBlock(BaseModel):
    id: str
    kind: str
    start: int
    end: int
    text: Optional[str] = None
    status: BlockStatus = "completed"
    route: str = "text"
    locator: Dict[str, Any] = Field(default_factory=dict)
    parent_id: Optional[str] = None
    attributes: Dict[str, Any] = Field(default_factory=dict)
    issues: List[ParseIssue] = Field(default_factory=list)


class ParseQualityReport(BaseModel):
    status: Literal["completed", "partial", "failed", "manual_review"]
    completeness: float = 0.0
    block_count: int = 0
    completed_blocks: int = 0
    unresolved_blocks: int = 0
    counts_by_kind: Dict[str, int] = Field(default_factory=dict)
    counts_by_status: Dict[str, int] = Field(default_factory=dict)
    issues: List[ParseIssue] = Field(default_factory=list)


class DocumentParseManifest(BaseModel):
    schema_version: str = "1.0"
    parser: str = "builtin"
    file_name: str = ""
    file_type: str = ""
    attempt: int = 1
    created_at: str = Field(
        default_factory=lambda: datetime.now(timezone.utc).isoformat()
    )
    blocks: List[ParseBlock] = Field(default_factory=list)
    report: ParseQualityReport


def rebuild_parse_report(manifest: DocumentParseManifest) -> None:
    """Derive quality solely from blocks after an enrichment stage mutates them."""
    blocks = manifest.blocks
    by_kind = Counter(block.kind for block in blocks)
    by_status = Counter(block.status for block in blocks)
    completed = by_status["completed"] + by_status["skipped"]
    unresolved = len(blocks) - completed
    issues = [issue for block in blocks for issue in block.issues]
    if not blocks:
        status = "failed"
        issues.append(ParseIssue(code="empty_document", message="Parser produced no blocks"))
    elif by_status["manual_review"]:
        status = "manual_review"
    else:
        status = "completed" if unresolved == 0 else "partial"
    manifest.report = ParseQualityReport(
        status=status,
        completeness=(completed / len(blocks)) if blocks else 0.0,
        block_count=len(blocks),
        completed_blocks=completed,
        unresolved_blocks=unresolved,
        counts_by_kind=dict(by_kind),
        counts_by_status=dict(by_status),
        issues=issues,
    )

