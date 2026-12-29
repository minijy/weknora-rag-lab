"""Loopback BGE-M3 embeddings and BGE-v2-M3 INT8 reranking; no downloads."""
import argparse
import json
import math
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import threading, select, socket, os
from pathlib import Path

EMBED_MODEL = "BAAI/bge-m3"
RANK_MODEL = "BAAI/bge-reranker-v2-m3-int8"


def inputs(payload, rank=False):
    if not isinstance(payload, dict):
        raise ValueError("Expected an object")
    if payload.get("model") != (RANK_MODEL if rank else EMBED_MODEL):
        raise ValueError("Wrong local model")
    texts = payload.get("documents") if rank else payload.get("input")
    if isinstance(texts, str) and not rank:
        texts = [texts]
    if not isinstance(texts, list) or not 0 < len(texts) <= (30 if rank else 256) or not all(isinstance(s, str) for s in texts):
        raise ValueError("Expected 1..30 documents or 1..256 embedding texts")
    if rank:
        if not isinstance(payload.get("query"), str) or not payload["query"].strip():
            raise ValueError("Nonempty query required")
    elif payload.get("input_type") not in ("query", "document"):
        raise ValueError("Explicit query/document input_type required")
    # BGE-M3 uses raw text with CLS pooling; E5 prefixes must not be added.
    return texts


class Replay:
    def __init__(self, root):
        self.vectors, self.scores = {}, {}
        for rows, queries in [("work/bge-recall-test/index-rows.json", "work/bge-recall-test/queries.json"),
                              ("work/recall-validation/candidate-allrows.json", "work/recall-validation/candidate-queries.json")]:
            for row in json.loads((root / rows).read_text()):
                self.vectors[row["EmbeddingContent"]] = row["vector"]
            for row in json.loads((root / queries).read_text()):
                self.vectors[row["Question"]] = row["Vector"]
        pools = json.loads((root / "outputs/rerank-reuse/frozen-pools.json").read_text())
        scores = {(r["suite"], r["id"]): r for r in json.loads((root / "outputs/rerank-reuse/scores.json").read_text())}
        for row in pools:
            score = scores[(row["suite"], row["id"])]
            assert [r["id"] for r in row["pool"]] == score["baseline_ids"]
            # Quantized scores can vary with original batch padding. Replay the
            # exact archived batch, never collapse duplicate text pairs.
            self.scores[(row["query"], tuple(p["passage"] for p in row["pool"]))] = score["scores"]
        assert all(len(v) == 1024 for v in self.vectors.values())

    def embed(self, texts, cancelled=lambda: False):
        try:
            return [self.vectors[s] for s in texts], 0
        except KeyError:
            raise ValueError("Replay cache miss; no inference or fuzzy matching allowed") from None

    def rank(self, query, texts):
        try:
            return self.scores[(query, tuple(texts))]
        except KeyError:
            raise ValueError("Replay pair cache miss; no inference or text repair allowed") from None


class Live:
    def __init__(self, embedding, reranker):
        self.embedding_path, self.reranker_path = embedding, reranker
        self.encoder = self.rank_session = None
        self.init_lock = threading.RLock()
        self.cpu_threads = max(1, min(16, int(os.getenv("BGE_CPU_THREADS", "2"))))
        self.batch_size = max(1, min(32, int(os.getenv("BGE_EMBED_BATCH_SIZE", "8"))))

    def embed(self, texts, cancelled=lambda: False):
        import torch
        from transformers import AutoModel, AutoTokenizer
        with self.init_lock:
            if self.encoder is None:
                torch.set_num_threads(self.cpu_threads)
                self.tokenizer = AutoTokenizer.from_pretrained(self.embedding_path, local_files_only=True)
                self.encoder = AutoModel.from_pretrained(self.embedding_path, local_files_only=True).eval()
        vectors, tokens = [], 0
        with torch.inference_mode():
            for start in range(0, len(texts), self.batch_size):
                if cancelled(): raise ConnectionAbortedError("Embedding client disconnected")
                batch = self.tokenizer(texts[start:start+self.batch_size], padding=True, truncation=True, max_length=512, return_tensors="pt")
                hidden = self.encoder(**batch).last_hidden_state[:, 0]
                vectors.extend(torch.nn.functional.normalize(hidden, dim=1).tolist())
                tokens += int(batch["attention_mask"].sum())
        return vectors, tokens

    def rank(self, query, texts):
        import numpy as np
        import onnxruntime as ort
        from transformers import AutoTokenizer
        with self.init_lock:
            if self.rank_session is None:
                self.rank_tokenizer = AutoTokenizer.from_pretrained(self.reranker_path, local_files_only=True)
                options = ort.SessionOptions()
                options.intra_op_num_threads, options.inter_op_num_threads = 2, 1
                self.rank_session = ort.InferenceSession(str(Path(self.reranker_path) / "onnx/model_quantized.onnx"), sess_options=options, providers=["CPUExecutionProvider"])
        scores = []
        for start in range(0, len(texts), 4):
            docs = texts[start:start+4]
            batch = self.rank_tokenizer([query]*len(docs), docs, truncation=True, padding=True, max_length=512, return_tensors="np")
            logits = self.rank_session.run(None, {x.name: batch[x.name].astype(np.int64) for x in self.rank_session.get_inputs()})[0].reshape(-1)
            scores.extend((1/(1+np.exp(-logits.astype(np.float64)))).tolist())
        return scores


def handler(backend, mode, embedding_concurrency=None):
    capacity = embedding_concurrency if embedding_concurrency is not None else int(os.getenv("BGE_EMBED_CONCURRENCY", "1"))
    capacity = max(1, min(8, capacity))
    embedding_slots = threading.BoundedSemaphore(capacity)
    rerank_slot = threading.Lock()
    class Handler(BaseHTTPRequestHandler):
        counters = {"embedding_requests": 0, "embedding_texts": 0, "rerank_requests": 0, "rerank_pairs": 0, "errors": 0}

        def log_message(self, *_):
            pass

        def reply(self, status, body):
            data = json.dumps(body, ensure_ascii=False, allow_nan=False).encode()
            self.send_response(status)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(data)))
            self.end_headers()
            self.wfile.write(data)

        def do_GET(self):
            if self.path == "/health":
                return self.reply(200, {"mode": mode, "dimension": 1024, "max_tokens": 512, "candidate_cap": 30, "embedding_concurrency": capacity, "cpu_threads": getattr(backend, "cpu_threads", None), "embedding_batch_size": getattr(backend, "batch_size", None), "counters": self.counters})
            if self.path == "/v1/models":
                return self.reply(200, {"object": "list", "data": [{"id": s, "object": "model"} for s in (EMBED_MODEL, RANK_MODEL)]})
            self.reply(404, {"error": "Unknown route"})

        def disconnected(self):
            try:
                return bool(select.select([self.connection], [], [], 0)[0]) and self.connection.recv(1, socket.MSG_PEEK) == b""
            except OSError:
                return True

        def do_POST(self):
            acquired = False
            if self.path not in ("/v1/embeddings", "/v1/rerank"):
                return self.reply(404, {"error": "Unknown route"})
            try:
                length = int(self.headers.get("Content-Length", "0"))
                if not 0 < length <= 16*1024*1024:
                    raise ValueError("Invalid request size")
                payload = json.loads(self.rfile.read(length))
                rank = self.path.endswith("/rerank")
                texts = inputs(payload, rank)
                compute = rerank_slot if rank else embedding_slots
                while not acquired:
                    if self.disconnected(): return
                    acquired = compute.acquire(timeout=0.25)
                if self.disconnected(): return
                if rank:
                    scores = backend.rank(payload["query"], texts)
                    if len(scores) != len(texts) or not all(math.isfinite(s) for s in scores):
                        raise RuntimeError("Invalid model scores")
                    self.counters["rerank_requests"] += 1
                    self.counters["rerank_pairs"] += len(texts)
                    return self.reply(200, {"results": [{"index": i, "relevance_score": score} for i, score in enumerate(scores)]})
                vectors, tokens = backend.embed(texts, cancelled=self.disconnected)
                if len(vectors) != len(texts) or not all(len(v)==1024 and all(math.isfinite(x) for x in v) for v in vectors):
                    raise RuntimeError("Invalid embedding vectors")
                self.counters["embedding_requests"] += 1
                self.counters["embedding_texts"] += len(texts)
                self.reply(200, {"object": "list", "model": EMBED_MODEL, "data": [{"object": "embedding", "index": i, "embedding": v} for i,v in enumerate(vectors)], "usage": {"prompt_tokens": tokens, "total_tokens": tokens}})
            except (ConnectionAbortedError, BrokenPipeError, ConnectionResetError):
                return
            except (ValueError, TypeError) as exc:
                self.counters["errors"] += 1
                self.reply(400, {"error": {"message": str(exc)}})
            except Exception:
                self.counters["errors"] += 1
                self.reply(500, {"error": {"message": "Local model execution failed"}})
            finally:
                if acquired: compute.release()
    return Handler


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--port", type=int, default=18440)
    parser.add_argument("--mode", choices=("live", "replay"), default="live")
    parser.add_argument("--replay-root", type=Path)
    parser.add_argument("--embedding", type=Path)
    parser.add_argument("--reranker", type=Path)
    args = parser.parse_args()
    if args.mode == "replay":
        if args.replay_root is None: parser.error("--replay-root required")
        backend = Replay(args.replay_root)
    else:
        if not args.embedding or not args.reranker: parser.error("--embedding and --reranker local directories required")
        backend = Live(args.embedding, args.reranker)
    with ThreadingHTTPServer(("127.0.0.1", args.port), handler(backend, args.mode)) as server:
        print(f"READY mode={args.mode} loopback=127.0.0.1:{args.port}", flush=True)
        server.serve_forever()


if __name__ == "__main__":
    main()
