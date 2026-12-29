"""Replay vector, SQLite BM25/RRF and cross-encoder ranking on fixed chunks."""
import argparse
from collections import defaultdict
import hashlib
import importlib
import json
import math
import os
from pathlib import Path
import re
import shutil
import sqlite3
import subprocess
import time
import unicodedata

from legal_chunk_quality import canonical

DOMAINS = {"customs_guide": "报关", "customs_rules": "报关", "robots_rfc": "技术规范", "csv_rfc": "技术规范"}
TYPES = {
    "表格字段与数值": (13, 14, 16),
    "流程与材料": (15, 17, 18),
    "法条条件与例外": (19, 22, 24),
    "期限与日期口径": (20, 21, 23),
    "术语与格式": (25, 26, 29, 31, 32),
    "协议规则与条件": (27, 28, 30, 33, 34),
    "语法与示例": (35, 36),
    "跨文档组合": (39, 40, 41, 42),
}
HAN = re.compile(r"[\u2e80-\u2eff\u3005\u3007\u3400-\u4dbf\u4e00-\u9fff\uf900-\ufaff\U00020000-\U000323af]+")


def sha(data):
    return hashlib.sha256(data).hexdigest()


def read_json(path):
    return json.loads(path.read_text(encoding="utf-8"))


def save_json(path, data):
    path.write_text(json.dumps(data, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")


def tokenize(text):
    # Match Lite's Han bigrams, preserving non-Han words and numbers.
    out = []
    for i, run in enumerate(re.split(f"({HAN.pattern})", text)):
        if i % 2:
            if len(run) > 1:
                out.extend(run[j:j+2] for j in range(len(run)-1))
            else:
                out.append(run)
        else:
            plain = "".join(" " if ch.isspace() or unicodedata.category(ch)[0] in "PS" else ch for ch in run)
            out.extend(plain.split())
    return out


def keywords(chunks, gold, depth):
    with sqlite3.connect(":memory:") as db:
        db.execute("CREATE VIRTUAL TABLE texts USING fts5(content, tokenize='unicode61')")
        db.executemany("INSERT INTO texts (rowid, content) VALUES (?, ?)",
                       ((i+1, " ".join(tokenize(row["embedding_text"]))) for i, row in enumerate(chunks)))
        for q in gold:
            terms = ['"' + t.replace('"', '""') + '"' + ("*" if len(t) == 1 and HAN.fullmatch(t) else "")
                     for t in tokenize(q["query"])]
            sql = "SELECT rowid FROM texts WHERE texts MATCH ? ORDER BY bm25(texts), rowid LIMIT ?"
            yield [rowid-1 for rowid, in db.execute(sql, (" OR ".join(terms), depth))] if terms else []


def fuse(vector, keyword):
    scores = defaultdict(float)
    for weight, hits in ((0.7, vector), (0.3, keyword)):
        for rank, idx in enumerate(hits, 1):
            scores[idx] += weight/(60+rank)
    return sorted(scores, key=lambda idx: (-scores[idx], idx))


def prepare(args):
    import numpy as np

    baseline = read_json(args.baseline)
    old = baseline["strategies"]["auto"]
    docs = baseline["corpus_sha256"] if args.all_documents else DOMAINS
    gold_raw = (args.dataset / "gold.jsonl").read_bytes()
    if sha(gold_raw) != baseline["gold_sha256"]:
        raise ValueError("Gold differs from the previous regression run")
    gold = []
    for line in gold_raw.decode().splitlines():
        q = json.loads(line)
        if not args.all_documents:
            if not all(e["doc"] in DOMAINS for e in q["evidence"]):
                continue
            number = int(q["id"].split("-")[1])
            q["type"] = next(name for name, ids in TYPES.items() if number in ids)
            q["domain"] = DOMAINS[q["evidence"][0]["doc"]]
        gold.append(q)

    chunks = []
    for doc in sorted(docs):
        corpus = (args.dataset / "corpus" / f"{doc}.md").read_bytes()
        if sha(corpus) != baseline["corpus_sha256"][doc]:
            raise ValueError(f"Previous parsed text changed for {doc}")
        command = [str(args.chunker.resolve()), "-strategy", "auto", "-size", str(baseline["size"]),
                   "-overlap", str(baseline["overlap"])]
        out = subprocess.run(command, input=corpus, capture_output=True, check=True, env={**os.environ, "LOG_LEVEL": "error"})
        doc_chunks = json.loads(out.stdout)["chunks"]
        expected = old["quality"]["documents"][doc]["chunk_count"]
        if len(doc_chunks) != expected:
            raise ValueError(f"Chunk count changed for {doc}: {len(doc_chunks)} != {expected}")
        chunks.extend(dict(row, doc=doc) for row in doc_chunks)

    spans = {(c["doc"], c["start"], c["end"]) for c in chunks}
    for q in old["queries"]:
        for h in q["hits"]:
            if h["doc"] in docs and (h["doc"], h["start"], h["end"]) not in spans:
                raise ValueError(f"Historical retrieved chunk missing: {h}")
    snapshot = {"chunks": chunks, "source_hashes": {d: baseline["corpus_sha256"][d] for d in docs},
                "gold_sha256": baseline["gold_sha256"], "splitter_sha256": sha(args.chunker.read_bytes())}
    save_json(args.out / "chunks.json", snapshot)
    fixed_hash = sha((args.out / "chunks.json").read_bytes())
    print(f"Saved {len(chunks)} fixed chunks; embedding {len(gold)} queries.", flush=True)

    embed = importlib.import_module("evaluate-legal-chunks").Embedder(args.embedding_url, baseline["model"])
    passages = embed.encode([c["embedding_text"] for c in chunks], "passage")
    queries = embed.encode([q["query"] for q in gold], "query")
    texts = [canonical(c["text"]) for c in chunks]
    for q, vector, keyword in zip(gold, queries, keywords(chunks, gold, args.depth), strict=True):
        ranked = np.argsort(-(passages @ vector), kind="stable").tolist()
        q["gold_chunks"] = [[i for i, c in enumerate(chunks)
                             if c["doc"] == e["doc"] and canonical(e["quote"]) in texts[i]]
                            for e in q["evidence"]]
        if not all(q["gold_chunks"]):
            raise ValueError(f"Missing evidence in frozen chunks for {q['id']}")
        q["vector_full"] = ranked
        q["vector"] = ranked[:args.depth]
        q["keyword"] = keyword
        q["rrf_full"] = fuse(q["vector"], keyword)
        q["rrf"] = q["rrf_full"][:args.depth]
    save_json(args.out / "candidates.json", {"embedding_model": baseline["model"], "snapshot_hash": fixed_hash,
                                             "depth": args.depth, "questions": gold})
    print("Saved ranked candidates.", flush=True)


def expand(args):
    source = args.previous
    data = read_json(source / "candidates.json")
    frozen = source / "chunks.json"
    if sha(frozen.read_bytes()) != data["snapshot_hash"]:
        raise ValueError("Candidate index refers to a different chunk snapshot")
    chunks = read_json(frozen)["chunks"]
    for q in data["questions"]:
        nearby_docs = list(dict.fromkeys(chunks[i]["doc"] for i in q["vector_full"][:20]))[:2]
        per_doc = defaultdict(list)
        for index in q["vector_full"]:
            doc = chunks[index]["doc"]
            if doc in nearby_docs and len(per_doc[doc]) < 16:
                per_doc[doc].append(index)
        q["rrf_base"] = q["rrf"]
        q["rrf"] = list(dict.fromkeys([*q["rrf"], *q["keyword"][:5],
            *(index for doc in nearby_docs for index in per_doc[doc])]))
    data["expansion"] = {"sparse_protected": 5, "dense_seed_depth": 20,
                         "dense_seed_documents": 2, "dense_per_document": 16}
    shutil.copyfile(frozen, args.out / "chunks.json")
    save_json(args.out / "candidates.json", data)


def rerank(args):
    from transformers import AutoTokenizer

    infile = args.out / "candidates.json"
    frozen = args.out / "chunks.json"
    data = read_json(infile)
    if sha(frozen.read_bytes()) != data["snapshot_hash"]:
        raise ValueError("Candidate index refers to a different chunk snapshot")
    chunks = read_json(frozen)["chunks"]
    tokenizer = AutoTokenizer.from_pretrained(args.reranker, local_files_only=True)
    model_id = args.model_id or args.reranker.parent.parent.name.removeprefix("models--").replace("--", "/")
    revision = args.reranker.name
    reuse = {}
    if args.reuse_scores:
        past = read_json(args.reuse_scores)
        if (past["snapshot_hash"], past["reranker"], past["reranker_revision"], past["reranker_max_tokens"]) != (
            data["snapshot_hash"], model_id, revision, 512
        ) or args.onnx:
            raise ValueError("Stored scores were produced by a different model or chunk snapshot")
        reuse = {(q["id"], q["query"]): dict(zip(q["rrf"], q["rerank_scores_in_rrf_order"], strict=True))
                 for q in past["questions"]}

    model = None
    def score(query, candidates):
        nonlocal model
        if not candidates:
            return []
        if args.onnx:
            import onnxruntime as ort
            if model is None:
                opts = ort.SessionOptions()
                opts.intra_op_num_threads = args.threads
                opts.inter_op_num_threads = 1
                model = ort.InferenceSession(str(args.onnx), sess_options=opts, providers=["CPUExecutionProvider"])
            names = [item.name for item in model.get_inputs()]
            encoded = tokenizer([query] * len(candidates), [chunks[i]["embedding_text"] for i in candidates],
                                truncation=True, max_length=512)
            order = sorted(range(len(candidates)), key=lambda i: len(encoded["input_ids"][i]))
            scores = [0.0] * len(candidates)
            for start in range(0, len(order), args.batch_size):
                group = order[start:start+args.batch_size]
                tokens = tokenizer.pad(
                    [{name: encoded[name][i] for name in encoded} for i in group], return_tensors="np")
                logits = model.run(["logits"], {name: tokens[name] for name in names})[0].flatten().tolist()
                for i, value in zip(group, logits, strict=True):
                    scores[i] = value
            return scores

        import torch
        from transformers import AutoModelForSequenceClassification
        if model is None:
            torch.set_num_threads(args.threads)
            model = AutoModelForSequenceClassification.from_pretrained(args.reranker, local_files_only=True).eval()
        scores = []
        with torch.inference_mode():
            for start in range(0, len(candidates), args.batch_size):
                group = candidates[start:start+args.batch_size]
                tokens = tokenizer([query]*len(group), [chunks[i]["embedding_text"] for i in group],
                                   padding=True, truncation=True, max_length=512, return_tensors="pt")
                scores.extend(model(**tokens).logits.flatten().tolist())
        return scores

    run = {
        "snapshot_hash": data["snapshot_hash"], "candidate_hash": sha(infile.read_bytes()), "chunks": len(chunks),
        "reranker_revision": revision, "reranker": model_id,
        "backend": args.onnx.name if args.onnx else "torch",
        "reranker_max_tokens": 512, "depth": data["depth"], "embedding_model": data["embedding_model"],
        "max_pool_size": max((len(q["rrf"]) for q in data["questions"]), default=0),
        "expansion": data.get("expansion"),
        "questions": [],
    }
    started = time.monotonic()
    for q in data["questions"]:
        candidates = q["rrf"]
        cached = reuse.get((q["id"], q["query"]), {})
        remaining = [i for i in candidates if i not in cached]
        computed = score(q["query"], remaining)
        scores_by_id = {**cached, **dict(zip(remaining, computed, strict=True))}
        scores = [scores_by_id[i] for i in candidates]
        if not all(map(math.isfinite, scores)):
            raise ValueError(f"Non-finite reranker score on {q['id']}")
        q["rerank"] = [candidates[i] for i in sorted(range(len(candidates)), key=lambda i: (-scores[i], i))]
        q["rerank_scores_in_rrf_order"] = scores
        run["questions"].append(q)
        print(q["id"], f"{time.monotonic()-started:.1f}s", flush=True)
    save_json(args.out / args.result_name, run)


def main():
    cli = argparse.ArgumentParser(description=__doc__)
    cli.add_argument("phase", choices=("prepare", "expand", "rerank"))
    cli.add_argument("--out", type=Path, required=True)
    cli.add_argument("--chunker", type=Path)
    cli.add_argument("--dataset", type=Path)
    cli.add_argument("--baseline", type=Path)
    cli.add_argument("--all-documents", action="store_true", help="Replay all documents and questions in the baseline")
    cli.add_argument("--embedding-url", default="http://127.0.0.1:11435/v1")
    cli.add_argument("--depth", type=int, default=50)
    cli.add_argument("--reranker", type=Path)
    cli.add_argument("--previous", type=Path)
    cli.add_argument("--onnx", type=Path)
    cli.add_argument("--model-id")
    cli.add_argument("--reuse-scores", type=Path)
    cli.add_argument("--result-name", default="results.json")
    cli.add_argument("--batch-size", type=int, default=8)
    cli.add_argument("--threads", type=int, default=4)
    args = cli.parse_args()
    if args.phase == "prepare" and (not all((args.baseline, args.chunker, args.dataset)) or args.depth < 5):
        cli.error("prepare requires --baseline, --chunker, --dataset and depth >= 5")
    if args.phase == "rerank" and not args.reranker:
        cli.error("rerank requires the local --reranker snapshot")
    if args.phase == "expand" and not args.previous:
        cli.error("expand requires --previous pointing to a frozen run")
    if args.batch_size < 1 or args.threads < 1:
        cli.error("batch size and threads must be positive")
    args.out.mkdir(parents=True, exist_ok=True)
    {"prepare": prepare, "expand": expand, "rerank": rerank}[args.phase](args)


if __name__ == "__main__":
    main()
