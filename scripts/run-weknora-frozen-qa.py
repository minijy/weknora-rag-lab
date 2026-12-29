#!/usr/bin/env python3
"""Upload hashed originals and capture single-turn ordinary WeKnora QA."""
import argparse
import hashlib
import json
import mimetypes
import os
import secrets
import time
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path
from urllib.error import HTTPError
from urllib.parse import urlsplit
from urllib.request import Request, urlopen


class RunAPI:
    def __init__(self, url):
        self.url = url.rstrip("/") + "/api/v1"
        self.token = ""

    def request(self, method, path, body=None, mime="application/json"):
        headers = {"Content-Type": mime}
        if self.token:
            headers["Authorization"] = "Bearer " + self.token
        if body is not None and not isinstance(body, bytes):
            body = json.dumps(body).encode()
        return urlopen(Request(self.url + path, body, headers, method=method), timeout=180)

    def json(self, method, path, body=None, mime="application/json"):
        with self.request(method, path, body, mime) as response:
            return json.load(response)

    def upload(self, kb, path):
        boundary = secrets.token_hex(20)
        mime = mimetypes.guess_type(path)[0] or "application/octet-stream"
        header = (f"--{boundary}\r\nContent-Disposition: form-data; name=\"file\"; "
                  f"filename=\"{path.name}\"\r\nContent-Type: {mime}\r\n\r\n").encode()
        data = header + path.read_bytes() + f"\r\n--{boundary}--\r\n".encode()
        return self.json("POST", f"/knowledge-bases/{kb}/knowledge/file", data,
                         f"multipart/form-data; boundary={boundary}")["data"]["id"]


def check_freeze(freeze, originals):
    for line in (freeze / "SHA256SUMS").read_text().splitlines():
        expected, name = line.split()
        if hashlib.sha256((freeze / name).read_bytes()).hexdigest() != expected:
            raise ValueError(f"Frozen manifest drift: {name}")
    sources = json.loads((freeze / "sources.json").read_text())
    for source in sources:
        path = originals / source["filename"]
        if hashlib.sha256(path.read_bytes()).hexdigest() != source["sha256"]:
            raise ValueError(f"Frozen original drift: {path.name}")
    return sources, [json.loads(line) for line in (freeze / "gold.jsonl").read_text().splitlines()]


def register_model(api, name, kind, url, key, dimensions=None, provider="openai"):
    params = {"base_url": url, "api_key": key, "provider": provider}
    if dimensions is not None:
        params["embedding_parameters"] = {"dimension": dimensions}
    return api.json("POST", "/models", {
        "name": name, "type": kind, "source": "remote", "parameters": params,
    })["data"]["id"]


def run_question(api, out, kb, chat, row):
    qid = row["id"]
    record = {"id": qid}
    try:
        sid = api.json("POST", "/sessions", {"title": qid})["data"]["id"]
        start = time.monotonic()
        stream_error = None
        with api.request("POST", f"/knowledge-chat/{sid}", {
            "query": row["question"], "knowledge_base_ids": [kb], "summary_model_id": chat,
            "disable_title": True, "agent_enabled": False, "web_search_enabled": False, "channel": "api",
        }) as response, (out / f"{qid}.sse").open("xb") as wire:
            for line in response:
                wire.write(line)
                if line.startswith(b"data:"):
                    try:
                        event = json.loads(line[5:])
                    except ValueError:
                        continue
                    if event.get("response_type") == "error":
                        detail = event.get("data") or {}
                        stream_error = detail.get("stage") or "provider_or_pipeline_error"
        if stream_error is not None:
            record["stream_error_stage"] = stream_error
        record["client_latency_ms"] = round((time.monotonic() - start) * 1000)
        record["session_id"] = sid
        payload = api.json("GET", f"/messages/{sid}/load?limit=10")
        (out / f"{qid}.messages.json").write_text(json.dumps(payload, ensure_ascii=False))
    except HTTPError as error:
        record["http_error"] = error.code
    except Exception as error:
        record["error_type"] = type(error).__name__
    (out / f"{qid}.json").write_text(json.dumps(record, ensure_ascii=False, indent=2) + "\n")
    failed = record.get("http_error") or record.get("error_type") or record.get("stream_error_stage")
    print(qid, failed or "captured", flush=True)
    return not failed


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--freeze", type=Path, required=True)
    p.add_argument("--originals", type=Path, required=True)
    p.add_argument("--out", type=Path, required=True)
    p.add_argument("--url", required=True)
    p.add_argument("--auth-output", type=Path, help="Optional private local test token file for review round-trip checks")
    p.add_argument("--generator-url", required=True)
    p.add_argument("--generator-model", required=True)
    p.add_argument("--generator-provider", default="openai")
    p.add_argument("--embedding-url", required=True)
    p.add_argument("--embedding-model", default="intfloat/multilingual-e5-small")
    p.add_argument("--embedding-size", type=int, default=384)
    p.add_argument("--rerank-url")
    p.add_argument("--rerank-model")
    p.add_argument("--chunk-strategy", choices=("auto", "heading"), default="auto")
    p.add_argument("--max-workers", type=int, default=2, choices=range(1, 5))
    args = p.parse_args()
    if urlsplit(args.url).hostname not in {"127.0.0.1", "localhost", "::1"}:
        p.error("This runner creates test data and must target an isolated loopback service")
    if bool(args.rerank_url) != bool(args.rerank_model):
        p.error("Specify the rerank URL and model together")
    sources, questions = check_freeze(args.freeze, args.originals)
    args.out.mkdir(mode=0o700)
    api = RunAPI(args.url)
    username = "freeze-" + secrets.token_hex(5)
    user = {"username": username, "email": username + "@example.test",
            "password": "Run1_" + secrets.token_urlsafe(18)}
    api.json("POST", "/auth/register", user)
    session = api.json("POST", "/auth/login", {"email": user["email"], "password": user["password"]})
    api.token = session.get("token") or session.get("data", {}).get("token")
    if not api.token:
        raise ValueError("Local login did not return a bearer token")
    if args.auth_output:
        fd = os.open(args.auth_output, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
        with os.fdopen(fd, "w") as secret:
            json.dump({"token": api.token}, secret)
    chat = register_model(api, args.generator_model, "KnowledgeQA", args.generator_url,
                          os.environ["WEKNORA_FROZEN_GENERATOR_KEY"], provider=args.generator_provider)
    embedding = register_model(api, args.embedding_model, "Embedding", args.embedding_url,
                               os.environ.get("WEKNORA_FROZEN_EMBEDDING_KEY", "local"), args.embedding_size)
    rerank = None
    if args.rerank_url:
        rerank = register_model(api, args.rerank_model, "Rerank", args.rerank_url,
                                os.environ.get("WEKNORA_FROZEN_RERANK_KEY", "local"), provider="cohere")
    kb = api.json("POST", "/knowledge-bases", {
        "name": "Frozen original document QA " + username, "type": "document", "embedding_model_id": embedding,
        "summary_model_id": chat, "chunking_config": {"strategy": args.chunk_strategy, "chunk_size": 512, "chunk_overlap": 80},
    })["data"]["id"]
    raw_report = {"kb": kb, "chunk_strategy": args.chunk_strategy, "generator_provider": args.generator_provider,
                  "freeze_sha256": hashlib.sha256((args.freeze / "SHA256SUMS").read_bytes()).hexdigest(),
                  "models": {"chat": args.generator_model, "embedding": args.embedding_model,
                                     "rerank": args.rerank_model}, "model_ids": {"chat": chat, "embedding": embedding,
                                     "rerank": rerank}, "documents": {}}
    for source in sources:
        kid = api.upload(kb, args.originals / source["filename"])
        raw_report["documents"][source["id"]] = {"id": kid, "filename": source["filename"], "status": None}
    end = time.monotonic() + 360
    while time.monotonic() < end:
        for entry in raw_report["documents"].values():
            if entry["status"] in ("completed", "failed", "manual_review"):
                continue
            status = api.json("GET", "/knowledge/" + entry["id"])["data"]
            entry["status"] = status.get("parse_status")
            entry["error"] = status.get("error_message")
        if all(x["status"] in ("completed", "failed", "manual_review") for x in raw_report["documents"].values()):
            break
        time.sleep(3)
    (args.out / "run.json").write_text(json.dumps(raw_report, ensure_ascii=False, indent=2) + "\n")
    print("uploads", {key: value["status"] for key, value in raw_report["documents"].items()}, flush=True)
    with ThreadPoolExecutor(max_workers=args.max_workers) as pool:
        results = list(pool.map(lambda row: run_question(api, args.out, kb, chat, row), questions))
    return 0 if all(results) and all(x["status"] == "completed" for x in raw_report["documents"].values()) else 1


if __name__ == "__main__":
    try:
        raise SystemExit(main())
    except HTTPError as problem:
        raise SystemExit(f"Local API returned HTTP {problem.code} for {urlsplit(problem.url).path}")
