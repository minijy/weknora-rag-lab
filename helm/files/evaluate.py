"""Submit one evaluation, wait for its durable result, and exit on its gate."""
import json
import os
import time
from urllib.error import HTTPError, URLError
from urllib.parse import urlencode
from urllib.request import Request, urlopen


def request(base, key, path, payload=None):
    data = json.dumps(payload).encode() if payload is not None else None
    headers = {"X-API-Key": key, "Content-Type": "application/json"}
    with urlopen(Request(base + path, data=data, headers=headers), timeout=30) as response:
        body = json.load(response)
    if not body.get("success"):
        raise RuntimeError("Evaluation API returned an unsuccessful response")
    return body["data"]


def main():
    base = os.environ["WEKNORA_EVAL_BASE_URL"].rstrip("/")
    key = os.environ["WEKNORA_EVAL_API_KEY"]
    deadline = time.monotonic() + int(os.environ.get("WEKNORA_EVAL_TIMEOUT_SECONDS", "3600"))
    # A submission is never retried because the server may have accepted it.
    task = request(base, key, "/api/v1/evaluation", {
        "dataset_id": os.environ.get("WEKNORA_EVAL_DATASET_ID", "default"),
        "knowledge_base_id": os.environ.get("WEKNORA_EVAL_KNOWLEDGE_BASE_ID", ""),
        "chat_id": os.environ.get("WEKNORA_EVAL_CHAT_MODEL_ID", ""),
        "rerank_id": os.environ.get("WEKNORA_EVAL_RERANK_MODEL_ID", ""),
    })["task"]
    endpoint = "/api/v1/evaluation?" + urlencode({"task_id": task["id"]})
    while time.monotonic() < deadline:
        try:
            state = request(base, key, endpoint)
        except HTTPError as error:
            if error.code < 500 and error.code not in (408, 429):
                raise
            time.sleep(10)
            continue
        except URLError:
            time.sleep(10)
            continue
        status = state["task"]["status"]
        if status in (2, 3):
            # Avoid printing source text, prompts, or model response payloads.
            print(json.dumps({"id": task["id"], "status": status,
                              "metrics": state.get("metric"),
                              "quality": state.get("quality")}, ensure_ascii=False))
            return 0 if status == 2 and state.get("quality", {}).get("passed") else 1
        time.sleep(10)
    print(json.dumps({"id": task["id"], "status": "poll_timeout"}))
    return 1


if __name__ == "__main__":
    raise SystemExit(main())
