import json

import requests

from docreader.chemistry.decimer import DecimerClient, DecimerUpload


PNG = b"\x89PNG\r\n\x1a\n" + b"crop"


class Response:
    def __init__(self, status, body, headers=None):
        self.status_code = status
        self.headers = headers or {}
        self._body = body
        self.content = body if isinstance(body, bytes) else json.dumps(body).encode()

    def json(self):
        if isinstance(self._body, bytes):
            raise ValueError("not json")
        return self._body


class Session:
    def __init__(self):
        self.requests = []
        self.responses = [
            Response(202, {"id": "a" * 32, "status": "queued"}),
            Response(200, _done()),
        ]

    def request(self, method, url, **kwargs):
        self.requests.append((method, url, kwargs))
        return self.responses.pop(0)

    def get(self, url, **kwargs):
        self.requests.append(("GET_MEDIA", url, kwargs))
        return Response(200, PNG)


def _done():
    job_id = "a" * 32
    return {
        "id": job_id,
        "status": "done",
        "stages": [{"name": "check", "state": "done"}],
        "pages": 1,
        "pagesProcessed": 1,
        "truncated": False,
        "structuresFound": 1,
        "structuresDropped": 0,
        "warnings": [],
        "results": [
            {
                "index": 0,
                "pageIndex": 0,
                "bbox": [10, 20, 100, 120],
                "smiles": "CCO",
                "inchikey": "LFQSCWFLJHTTHZ-UHFFFAOYSA-N",
                "molfile": "mol",
                "valid": True,
                "validBy": "rdkit",
                "isStructure": True,
                "confidence": 0.98,
                "incomplete": False,
                "name": "ethanol",
                "nameTier": "pin_verified",
                "nameVerified": "opsin",
                "cropUrl": f"/api/jobs/{job_id}/media/crop-0.png",
            }
        ],
    }


def test_job_contract_is_parsed_and_crop_is_downloaded():
    session = Session()
    client = DecimerClient(
        "http://decimer.internal:8090",
        session=session,
        poll_interval=0.01,
        sleep=lambda _: None,
    )

    job = client.analyse(
        [DecimerUpload("case.pdf", b"%PDF", "application/pdf")]
    )

    assert job.status == "done"
    assert job.results[0].smiles == "CCO"
    assert job.results[0].crop == PNG
    assert session.requests[0][0:2] == (
        "POST",
        "http://decimer.internal:8090/api/jobs",
    )
    assert session.requests[0][2]["files"][0][0] == "file"


def test_absolute_crop_url_is_rejected_to_prevent_ssrf():
    session = Session()
    body = _done()
    body["results"][0]["cropUrl"] = "https://attacker.invalid/secret"
    session.responses[1] = Response(200, body)
    client = DecimerClient(
        "http://decimer.internal:8090",
        session=session,
        poll_interval=0.01,
        sleep=lambda _: None,
    )

    try:
        client.analyse([DecimerUpload("case.pdf", b"%PDF", "application/pdf")])
    except Exception as error:
        assert getattr(error, "code", None) == "decimer_unsafe_media_url"
    else:
        raise AssertionError("unsafe media URL was accepted")


def test_poll_connection_failure_is_retryable():
    class Broken(Session):
        def request(self, method, url, **kwargs):
            if method == "POST":
                return Response(202, {"id": "a" * 32, "status": "queued"})
            raise requests.ConnectionError("down")

    client = DecimerClient(
        "http://decimer.internal:8090",
        session=Broken(),
        poll_interval=0.01,
        max_retries=0,
        sleep=lambda _: None,
    )
    try:
        client.analyse([DecimerUpload("case.pdf", b"%PDF", "application/pdf")])
    except Exception as error:
        assert getattr(error, "code", None) == "decimer_unreachable"
        assert getattr(error, "retryable", False)
    else:
        raise AssertionError("connection failure was accepted")
