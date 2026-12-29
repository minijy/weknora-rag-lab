"""Small, defensive client for the self-hosted DECIMER.ai job API.

The client intentionally knows only DECIMER's public job contract.  Model
services, Redis and chemistry validation stay behind DECIMER's API boundary.
"""

from __future__ import annotations

import logging
import time
from dataclasses import dataclass, field
from typing import Any, Callable, Iterable, Mapping, Optional
from urllib.parse import urljoin, urlsplit

import requests

logger = logging.getLogger(__name__)

_TERMINAL = {"done", "failed"}
_RETRYABLE_HTTP = {429, 502, 503, 504}


class DecimerError(RuntimeError):
    """A stable error that can be recorded in the parse manifest."""

    def __init__(self, code: str, message: str, *, retryable: bool = False):
        super().__init__(message)
        self.code = code
        self.retryable = retryable


@dataclass(frozen=True)
class DecimerUpload:
    name: str
    data: bytes
    content_type: str
    source_ref: str = ""
    # Original document page/image ordinal represented by this upload. For a
    # split PDF this is the first page in the PDF fragment; for extracted
    # Office images it is the image's ordinal in the source document.
    page_offset: int = 0


@dataclass(frozen=True)
class DecimerResult:
    index: int
    page_index: int
    bbox: tuple[int, int, int, int]
    smiles: str
    inchikey: str
    molfile: str
    valid: bool
    valid_by: Optional[str]
    is_structure: Optional[bool]
    confidence: float
    incomplete: bool
    name: Optional[str]
    name_tier: Optional[str]
    name_verified: Optional[str]
    crop_url: str
    crop: bytes = field(default=b"", repr=False)


@dataclass(frozen=True)
class DecimerJob:
    id: str
    status: str
    results: tuple[DecimerResult, ...]
    pages: int
    pages_processed: int
    structures_found: int
    structures_dropped: int
    truncated: bool
    warnings: tuple[Mapping[str, Any], ...]
    stages: tuple[Mapping[str, Any], ...]
    error: Optional[str] = None


class DecimerClient:
    """Submit a document, wait for completion and download result crops."""

    def __init__(
        self,
        base_url: str,
        *,
        connect_timeout: float = 5.0,
        request_timeout: float = 30.0,
        total_timeout: float = 900.0,
        poll_interval: float = 1.0,
        max_retries: int = 2,
        max_json_bytes: int = 8 * 1024 * 1024,
        max_crop_bytes: int = 20 * 1024 * 1024,
        session: Optional[requests.Session] = None,
        monotonic: Callable[[], float] = time.monotonic,
        sleep: Callable[[float], None] = time.sleep,
    ):
        self.base_url = self._validate_base_url(base_url)
        self.connect_timeout = max(0.1, connect_timeout)
        self.request_timeout = max(0.1, request_timeout)
        self.total_timeout = max(0.1, total_timeout)
        self.poll_interval = max(0.05, poll_interval)
        self.max_retries = max(0, max_retries)
        self.max_json_bytes = max(1024, max_json_bytes)
        self.max_crop_bytes = max(1024, max_crop_bytes)
        self.session = session or requests.Session()
        self._monotonic = monotonic
        self._sleep = sleep

    @staticmethod
    def _validate_base_url(value: str) -> str:
        parsed = urlsplit((value or "").strip())
        if (
            parsed.scheme not in {"http", "https"}
            or not parsed.hostname
            or parsed.username
            or parsed.password
            or parsed.query
            or parsed.fragment
        ):
            raise ValueError("DECIMER base URL must be an http(s) origin without credentials")
        return value.rstrip("/") + "/"

    def analyse(self, uploads: Iterable[DecimerUpload]) -> DecimerJob:
        parts = tuple(uploads)
        if not parts:
            raise ValueError("DECIMER requires at least one upload")
        deadline = self._monotonic() + self.total_timeout
        created = self._create_job(parts, deadline)
        job_id = self._required_str(created, "id")
        payload = created
        while str(payload.get("status", "")) not in _TERMINAL:
            self._wait(deadline, self.poll_interval)
            payload = self._json_request(
                "GET", f"api/jobs/{job_id}", deadline=deadline, retry=True
            )
        if payload.get("status") == "failed":
            message = str(payload.get("error") or "DECIMER job failed")
            raise DecimerError("decimer_job_failed", message, retryable=True)
        job = self._parse_job(payload)
        results = tuple(self._with_crop(job.id, result, deadline) for result in job.results)
        return DecimerJob(**{**job.__dict__, "results": results})

    def _create_job(
        self, uploads: tuple[DecimerUpload, ...], deadline: float
    ) -> Mapping[str, Any]:
        files = [
            ("file", (part.name, part.data, part.content_type))
            for part in uploads
        ]
        # A retry after a 429/503 is safe enough for the self-hosted service:
        # those responses are emitted before admission.  Ambiguous connection
        # failures are not retried here, avoiding duplicate jobs.
        return self._json_request(
            "POST", "api/jobs", deadline=deadline, files=files, retry_status=True
        )

    def _json_request(
        self,
        method: str,
        path: str,
        *,
        deadline: float,
        files: Optional[list[tuple[str, tuple[str, bytes, str]]]] = None,
        retry: bool = False,
        retry_status: bool = False,
    ) -> Mapping[str, Any]:
        attempts = self.max_retries + 1 if (retry or retry_status) else 1
        last_error: Optional[Exception] = None
        for attempt in range(attempts):
            self._remaining(deadline)
            try:
                response = self.session.request(
                    method,
                    urljoin(self.base_url, path),
                    files=files,
                    timeout=(
                        self.connect_timeout,
                        min(self.request_timeout, self._remaining(deadline)),
                    ),
                    allow_redirects=False,
                    headers={"Accept": "application/json"},
                )
            except requests.RequestException as error:
                last_error = error
                if not retry or attempt + 1 >= attempts:
                    raise DecimerError(
                        "decimer_unreachable", "DECIMER service is unreachable", retryable=True
                    ) from error
                self._wait(deadline, self._backoff(attempt))
                continue
            if response.status_code in _RETRYABLE_HTTP and retry_status and attempt + 1 < attempts:
                self._wait(deadline, self._retry_after(response, attempt))
                continue
            if response.status_code >= 400:
                retryable = response.status_code in _RETRYABLE_HTTP
                raise DecimerError(
                    f"decimer_http_{response.status_code}",
                    self._api_error(response),
                    retryable=retryable,
                )
            if len(response.content) > self.max_json_bytes:
                raise DecimerError("decimer_response_too_large", "DECIMER response is too large")
            try:
                body = response.json()
            except ValueError as error:
                raise DecimerError(
                    "decimer_invalid_json", "DECIMER returned invalid JSON"
                ) from error
            if not isinstance(body, Mapping):
                raise DecimerError("decimer_invalid_response", "DECIMER returned an invalid object")
            return body
        raise DecimerError(
            "decimer_unreachable",
            str(last_error or "request failed"),
            retryable=True,
        )

    def _with_crop(
        self, job_id: str, result: DecimerResult, deadline: float
    ) -> DecimerResult:
        expected_prefix = f"/api/jobs/{job_id}/media/"
        parsed = urlsplit(result.crop_url)
        if parsed.scheme or parsed.netloc or not parsed.path.startswith(expected_prefix):
            raise DecimerError(
                "decimer_unsafe_media_url", "DECIMER returned an unsafe crop URL"
            )
        try:
            response = self.session.get(
                urljoin(self.base_url, parsed.path.lstrip("/")),
                timeout=(
                    self.connect_timeout,
                    min(self.request_timeout, self._remaining(deadline)),
                ),
                allow_redirects=False,
                headers={"Accept": "image/png"},
            )
        except requests.RequestException as error:
            raise DecimerError(
                "decimer_crop_unreachable", "DECIMER crop could not be downloaded", retryable=True
            ) from error
        if response.status_code >= 400:
            raise DecimerError(
                f"decimer_crop_http_{response.status_code}",
                "DECIMER crop could not be downloaded",
                retryable=response.status_code in _RETRYABLE_HTTP,
            )
        if len(response.content) > self.max_crop_bytes:
            raise DecimerError("decimer_crop_too_large", "DECIMER crop is too large")
        if not response.content.startswith(b"\x89PNG\r\n\x1a\n"):
            raise DecimerError("decimer_invalid_crop", "DECIMER crop is not a PNG image")
        return DecimerResult(**{**result.__dict__, "crop": response.content})

    def _parse_job(self, body: Mapping[str, Any]) -> DecimerJob:
        results = []
        raw_results = body.get("results") or []
        if not isinstance(raw_results, list):
            raise DecimerError("decimer_invalid_response", "DECIMER results are invalid")
        for raw in raw_results:
            if not isinstance(raw, Mapping):
                raise DecimerError("decimer_invalid_response", "DECIMER result is invalid")
            bbox = raw.get("bbox")
            if not isinstance(bbox, (list, tuple)) or len(bbox) != 4:
                raise DecimerError("decimer_invalid_response", "DECIMER bbox is invalid")
            results.append(
                DecimerResult(
                    index=int(raw.get("index", len(results))),
                    page_index=int(raw.get("pageIndex", 0)),
                    bbox=tuple(int(value) for value in bbox),
                    smiles=str(raw.get("smiles") or ""),
                    inchikey=str(raw.get("inchikey") or ""),
                    molfile=str(raw.get("molfile") or ""),
                    valid=bool(raw.get("valid", False)),
                    valid_by=self._optional_str(raw.get("validBy")),
                    is_structure=(
                        raw.get("isStructure")
                        if isinstance(raw.get("isStructure"), bool)
                        else None
                    ),
                    confidence=float(raw.get("confidence") or 0.0),
                    incomplete=bool(raw.get("incomplete", False)),
                    name=self._optional_str(raw.get("name")),
                    name_tier=self._optional_str(raw.get("nameTier")),
                    name_verified=self._optional_str(raw.get("nameVerified")),
                    crop_url=self._required_str(raw, "cropUrl"),
                )
            )
        warnings = body.get("warnings") if isinstance(body.get("warnings"), list) else []
        stages = body.get("stages") if isinstance(body.get("stages"), list) else []
        return DecimerJob(
            id=self._required_str(body, "id"),
            status=self._required_str(body, "status"),
            results=tuple(results),
            pages=int(body.get("pages") or 0),
            pages_processed=int(body.get("pagesProcessed") or 0),
            structures_found=int(body.get("structuresFound") or 0),
            structures_dropped=int(body.get("structuresDropped") or 0),
            truncated=bool(body.get("truncated", False)),
            warnings=tuple(item for item in warnings if isinstance(item, Mapping)),
            stages=tuple(item for item in stages if isinstance(item, Mapping)),
            error=self._optional_str(body.get("error")),
        )

    def _remaining(self, deadline: float) -> float:
        remaining = deadline - self._monotonic()
        if remaining <= 0:
            raise DecimerError("decimer_timeout", "DECIMER job timed out", retryable=True)
        return remaining

    def _wait(self, deadline: float, seconds: float) -> None:
        self._sleep(min(max(0.0, seconds), self._remaining(deadline)))

    @staticmethod
    def _backoff(attempt: int) -> float:
        return min(8.0, 0.5 * (2**attempt))

    def _retry_after(self, response: requests.Response, attempt: int) -> float:
        try:
            return min(30.0, max(0.1, float(response.headers.get("Retry-After", ""))))
        except ValueError:
            return self._backoff(attempt)

    @staticmethod
    def _api_error(response: requests.Response) -> str:
        try:
            body = response.json()
            detail = body.get("detail", {}) if isinstance(body, Mapping) else {}
            if isinstance(detail, Mapping) and detail.get("message"):
                return str(detail["message"])
        except ValueError:
            pass
        return f"DECIMER request failed with HTTP {response.status_code}"

    @staticmethod
    def _required_str(body: Mapping[str, Any], key: str) -> str:
        value = body.get(key)
        if not isinstance(value, str) or not value:
            raise DecimerError("decimer_invalid_response", f"DECIMER response is missing {key}")
        return value

    @staticmethod
    def _optional_str(value: Any) -> Optional[str]:
        return value if isinstance(value, str) and value else None
