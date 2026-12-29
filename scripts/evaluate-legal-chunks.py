"""Evaluate evidence retrieval using fixed, already-parsed legal documents."""
import argparse
from collections import Counter
import hashlib
import json
import os
from pathlib import Path
import re
import statistics
import subprocess
import time
import urllib.request

import numpy as np

from legal_chunk_quality import audit, canonical, has_table_records, quality_markdown, structural_split


class Embedder:
    def __init__(self, base, model):
        self.endpoint = base.rstrip("/") + "/embeddings"
        self.model = model
        self.cache = {}
        self.seconds = 0.0

    def encode(self, texts, prefix):
        inputs = [prefix + ": " + text for text in texts]
        missing = list(dict.fromkeys(x for x in inputs if x not in self.cache))
        for start in range(0, len(missing), 16):
            batch = missing[start:start + 16]
            headers = {"Content-Type": "application/json"}
            if key := os.getenv("CHUNK_EVAL_API_KEY"):
                headers["Authorization"] = "Bearer " + key
            req = urllib.request.Request(self.endpoint, json.dumps({
                "model": self.model, "input": batch,
            }).encode(), headers)
            started = time.perf_counter()
            with urllib.request.urlopen(req, timeout=90) as res:
                data = sorted(json.load(res)["data"], key=lambda r: r["index"])
            self.seconds += time.perf_counter() - started
            if [r["index"] for r in data] != list(range(len(batch))):
                raise ValueError("Embedding response did not match the batch")
            matrix = np.asarray([r["embedding"] for r in data], dtype=np.float32)
            norms = np.linalg.norm(matrix, axis=1, keepdims=True)
            if not np.isfinite(matrix).all() or not np.isfinite(norms).all() or np.any(norms <= 0):
                raise ValueError("Embedding response contained invalid vectors")
            self.cache.update(zip(batch, matrix / norms))
        return np.stack([self.cache[x] for x in inputs])


def semantic_split(text, embed, size, overlap, threshold):
    # Split oversized lines into short windows, then use adjacent windows'
    # similarity as a boundary signal. A hard character cap still applies.
    ends = sorted({m.end() for m in re.finditer(r"[^。！？；\n]{0,119}[。！？；\n]|[^。！？；\n]{1,120}", text)} | {len(text)})
    spans = list(zip([0, *ends[:-1]], ends))
    units = [(a, b) for a, b in spans if text[a:b].strip()]
    if not units:
        return []
    vectors = embed.encode([text[a:b].strip() for a, b in units], "passage")
    similarities = np.sum(vectors[:-1] * vectors[1:], axis=1)
    result = []
    start = units[0][0]
    for i, (left, right) in enumerate(units):
        should_cut = i and (right - start > size or (left - start >= size // 2 and similarities[i - 1] < threshold))
        if should_cut:
            end = units[i - 1][1]
            result.append((start, end))
            start = max(end - overlap, right - size)
    result.append((start, units[-1][1]))
    return [{"start": a, "end": b, "text": text[a:b], "embedding_text": text[a:b].strip()} for a, b in result]


def score(gold, rows, chunk_vectors, query_vectors, diagnostics=False):
    outputs = []
    for example, vector in zip(gold, query_vectors):
        ordered = np.argsort(-(chunk_vectors @ vector), kind="stable")
        evidence = [(e["doc"], canonical(e["quote"])) for e in example["evidence"]]
        hit_ranks = [None] * len(evidence)
        hits = []
        first_candidates = [None] * len(evidence)
        matching_contexts = [{} for _ in evidence]
        source_ranks = Counter()
        for rank, index in enumerate(ordered if diagnostics else ordered[:10], 1):
            chunk = rows[index]
            if diagnostics:
                source_ranks[chunk["doc"]] += 1
            matched = [i for i, (doc, quote) in enumerate(evidence)
                       if chunk["doc"] == doc and quote in chunk["canonical_text"]]
            for i in matched:
                if rank <= 10 and hit_ranks[i] is None:
                    hit_ranks[i] = rank
                if diagnostics:
                    context = chunk["embedding_text"].removesuffix(chunk["text"].strip()).strip()
                    candidate = {
                        "rank": rank, "doc": chunk["doc"],
                        "rank_within_document": source_ranks[chunk["doc"]],
                        "start": chunk["start"], "end": chunk["end"],
                        "context": context,
                        "decision": chunk.get("decision"),
                    }
                    if first_candidates[i] is None:
                        first_candidates[i] = candidate
                    if len(matching_contexts[i]) < 8:
                        matching_contexts[i].setdefault(context, candidate)
            if rank <= 10:
                hits.append({"rank": rank, "doc": chunk["doc"], "start": chunk["start"], "end": chunk["end"],
                             "matched_evidence": matched})
        result = {"id": example["id"], "query": example["query"], "evidence_ranks": hit_ranks, "hits": hits}
        if diagnostics:
            result["first_evidence_candidates"] = first_candidates
            result["evidence_candidates_by_context"] = [list(matches.values()) for matches in matching_contexts]
        outputs.append(result)
    return outputs


def metrics(rows):
    ranks = [row["evidence_ranks"] for row in rows]
    stats = {"mrr@10": statistics.fmean(1 / min(r for r in row if r) if any(row) else 0 for row in ranks)}
    for k in (1, 3, 5, 10):
        stats[f"recall@{k}"] = statistics.fmean(sum(r is not None and r <= k for r in row) / len(row) for row in ranks)
        stats[f"all_evidence@{k}"] = statistics.fmean(all(r is not None and r <= k for r in row) for row in ranks)
    return stats


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--chunker", type=Path, required=True)
    parser.add_argument("--dataset", type=Path, required=True)
    parser.add_argument("--out", type=Path, required=True)
    parser.add_argument("--diagnostics", action="store_true", help="Report full candidate ranks and context for each evidence span")
    parser.add_argument("--omit-embedding-context", action="append", default=[], metavar="SIGNAL",
                        help="Use raw chunk text for the given Auto signal without changing chunk boundaries")
    parser.add_argument("--base-url", default="http://127.0.0.1:11435/v1")
    parser.add_argument("--model", default="intfloat/multilingual-e5-small")
    parser.add_argument("--size", type=int, default=512)
    parser.add_argument("--overlap", type=int, default=80)
    parser.add_argument("--semantic-threshold", type=float, default=0.75)
    parser.add_argument("--strategies", nargs="+", choices=("legacy", "recursive", "auto", "semantic", "structure", "structure-sat", "structure-table",
                        "llamaindex-raw", "llamaindex-capped", "llamaindex-legal"),
                        default=("legacy", "recursive", "auto", "semantic"))
    parser.add_argument("--sat-model", type=Path, help="Local SaT model snapshot")
    parser.add_argument("--sat-tokenizer", type=Path, help="Local XLM-R tokenizer file or directory")
    parser.add_argument("--llamaindex-percentile", type=int, default=95,
                        help="LlamaIndex semantic distance percentile for node boundaries")
    args = parser.parse_args()
    if not 1 <= args.llamaindex_percentile <= 99:
        parser.error("LlamaIndex percentile must be between 1 and 99")
    if args.size < 240 or not 0 <= args.overlap < args.size // 2 or not -1 <= args.semantic_threshold <= 1:
        parser.error("Require size >= 240, overlap < half of size, and threshold in [-1, 1]")

    corpus = {p.stem: p.read_text(encoding="utf-8") for p in sorted((args.dataset / "corpus").glob("*.md"))}
    gold_path = args.dataset / "gold.jsonl"
    gold = [json.loads(line) for line in gold_path.read_text(encoding="utf-8").splitlines() if line.strip()]
    if not corpus or not gold or len({row["id"] for row in gold}) != len(gold):
        parser.error("Expected a corpus and nonempty gold labels with unique IDs")
    for example in gold:
        if not example["query"].strip() or not example["evidence"]:
            parser.error(f"Empty query or evidence for {example['id']}")
        for evidence in example["evidence"]:
            quote = canonical(evidence["quote"])
            if not quote or evidence["doc"] not in corpus or (
                not args.diagnostics and quote not in canonical(corpus[evidence["doc"]])
            ):
                parser.error(f"Evidence {example['id']} is absent from {evidence['doc']}: {evidence['quote']}")

    sentence_model = None
    if "structure-sat" in args.strategies:
        if not args.sat_model or not args.sat_tokenizer or not args.sat_model.is_dir() or not args.sat_tokenizer.exists():
            parser.error("structure-sat requires local --sat-model and --sat-tokenizer")
        from onnxruntime import SessionOptions
        from wtpsplit_lite import SaT
        options = SessionOptions()
        options.intra_op_num_threads = 2
        options.inter_op_num_threads = 1
        sentence_model = SaT(args.sat_model, tokenizer_name_or_path=args.sat_tokenizer,
                             ort_providers=["CPUExecutionProvider"], ort_kwargs={"sess_options": options})

    embed = Embedder(args.base_url, args.model)
    llamaindex = None
    if any(strategy.startswith("llamaindex-") for strategy in args.strategies):
        from importlib.metadata import version
        from llamaindex_legal_chunking import LlamaIndexChunker
        llamaindex = LlamaIndexChunker(embed, args.llamaindex_percentile)
    queries = embed.encode([x["query"] for x in gold], "query")
    report = {"model": args.model, "dimensions": int(queries.shape[1]), "queries": len(gold),
              "size": args.size, "overlap": args.overlap, "semantic_threshold": args.semantic_threshold,
              "gold_sha256": hashlib.sha256(gold_path.read_bytes()).hexdigest(),
              "corpus_sha256": {key: hashlib.sha256(text.encode()).hexdigest() for key, text in corpus.items()},
              "strategies": {}}
    if args.omit_embedding_context:
        report["omitted_embedding_context_signals"] = args.omit_embedding_context
    if llamaindex is not None:
        report["llamaindex"] = {
            "version": version("llama-index-core"), "buffer_size": 1,
            "percentile": args.llamaindex_percentile, "sentence_unit_max_chars": 120,
        }
    if sentence_model is not None:
        report["sentence_model_snapshot"] = args.sat_model.name
    for strategy in dict.fromkeys(args.strategies):
        chunks, tiers = [], {}
        start = time.perf_counter()
        before = embed.seconds
        for doc, text in corpus.items():
            if strategy.startswith("llamaindex-"):
                parts, tiers[doc] = llamaindex.split(text, strategy, args.size, args.overlap)
            elif strategy == "semantic":
                parts = semantic_split(text, embed, args.size, args.overlap, args.semantic_threshold)
                tiers[doc] = "semantic"
            elif strategy in ("structure", "structure-sat") or (strategy == "structure-table" and has_table_records(text)):
                parts = structural_split(text, args.size, args.overlap,
                                         sentence_model if strategy == "structure-sat" else None)
                tiers[doc] = strategy
            else:
                run = subprocess.run([str(args.chunker.resolve()), "-strategy", "legacy" if strategy == "structure-table" else strategy,
                                      "-size", str(args.size), "-overlap", str(args.overlap)],
                                     input=text, text=True, capture_output=True, check=True)
                parsed = json.loads(run.stdout)
                parts = parsed["chunks"]
                tiers[doc] = parsed["tier"]
            for part in parts:
                if (part.get("decision") or {}).get("signal") in args.omit_embedding_context:
                    part = {**part, "embedding_text": part["text"].strip()}
                chunks.append({**part, "doc": doc, "canonical_text": canonical(part["text"])})
        split_seconds = time.perf_counter() - start
        quality = audit(corpus, gold, chunks, args.size)
        vectors = embed.encode([part["embedding_text"] for part in chunks], "passage")
        rows = score(gold, chunks, vectors, queries, args.diagnostics)
        if args.diagnostics:
            parsed = {doc: canonical(text) for doc, text in corpus.items()}
            for example, row in zip(gold, rows):
                row["evidence_present_in_parse"] = [
                    canonical(evidence["quote"]) in parsed[evidence["doc"]] for evidence in example["evidence"]
                ]
        auto_routes = {}
        if strategy == "auto":
            for doc in corpus:
                decisions = [part["decision"] for part in chunks if part["doc"] == doc]
                auto_routes[doc] = {
                    "routes": dict(Counter(d["strategy"] for d in decisions)),
                    "signals": dict(Counter(d["signal"] for d in decisions)),
                    "rejections": dict(Counter(r for d in decisions for r in d.get("rejected", []))),
                }
        report["strategies"][strategy] = {"tiers": tiers, "chunks": len(chunks), "auto_routes": auto_routes,
            "split_seconds_including_boundary_embedding": split_seconds,
            "embedding_request_seconds_cache_shared": embed.seconds - before, "metrics": metrics(rows), "queries": rows, "quality": quality}
        print(strategy, len(chunks), report["strategies"][strategy]["metrics"], flush=True)
    args.out.mkdir(parents=True, exist_ok=True)
    (args.out / "recall.json").write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    (args.out / "quality.md").write_text(quality_markdown(report["strategies"]), encoding="utf-8")
    summary = ["# 法律文本切片召回评测", "",
               f"共 {len(corpus)} 份固定解析稿，{len(gold)} 个问题，Embedding 为 {args.model}。", "",
               "| 切片 | 块数 | Recall@1 | Recall@5 | Recall@10 | 全证据@5 | MRR@10 |",
               "|---|---:|---:|---:|---:|---:|---:|"]
    for strategy, result in report["strategies"].items():
        m = result["metrics"]
        summary.append(f"| {strategy} | {result['chunks']} | {m['recall@1']:.1%} | {m['recall@5']:.1%} | "
                       f"{m['recall@10']:.1%} | {m['all_evidence@5']:.1%} | {m['mrr@10']:.3f} |")
    summary.extend(["", "Recall 衡量前 K 个块覆盖的标注证据比例，按问题取平均。全证据@5 统计在前五块找齐所有证据的问题比例。",
                    "本轮仅比较纯向量召回，评测文本是固定解析稿。结果不代表原件解析准确率、线上混合检索或正式验收。"])
    (args.out / "recall.md").write_text("\n".join(summary) + "\n", encoding="utf-8")


if __name__ == "__main__":
    main()
