"""Compare embedding coverage and reranker order on independently frozen inputs."""

import argparse
from collections import defaultdict
import hashlib
import importlib
import json
from pathlib import Path
import re
import time

shared = importlib.import_module("evaluate-professional-retrieval")
LANGUAGE = re.compile(r"[\u3400-\u9fff]")
QWEN_TASK = "Given a web search query, retrieve relevant passages that answer the query"
QWEN_RANK_TASK = QWEN_TASK


def digest(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def load_runs(root):
    spec = json.loads((root / "suite.json").read_text())
    for suite in spec:
        path = root / suite["name"]
        chunks_path = path / "chunks.json"
        candidates_path = path / "candidates.json"
        candidates = shared.read_json(candidates_path)
        baseline = shared.read_json(path / "baseline.json")
        if not (digest(chunks_path) == candidates["snapshot_hash"] == baseline["snapshot_hash"]
                and digest(candidates_path) == baseline["candidate_hash"]):
            raise ValueError(f"Frozen files do not match for {suite['name']}")
        archived = {q["id"]: q for q in baseline["questions"]}
        chunks = shared.read_json(chunks_path)["chunks"]
        docs = [chunk["doc"] for chunk in chunks]
        questions = []
        for q in candidates["questions"]:
            if q.get("group") in suite.get("exclude_groups", []):
                continue
            saved = archived[q["id"]]
            if q["query"] != saved["query"] or q["rrf"] != saved["rrf"]:
                raise ValueError(f"Archived rerank inputs changed for {q['id']}")
            reproduced = pool_for(q, q["vector_full"], docs, candidates["depth"],
                                  candidates.get("expansion"), q.get("vector_en", []))
            if reproduced != q["rrf"]:
                raise ValueError(f"Candidate policy cannot replay the archived pool for {q['id']}")
            q["baseline_rerank"] = saved.get("model_rerank", saved["rerank"])
            q["eligible"] = bool(q["gold_chunks"]) and all(q["gold_chunks"])
            questions.append(q)
        yield suite["name"], chunks, questions, candidates, baseline


def measure(q, ranking, k=None):
    if k is not None:
        ranking = ranking[:k]
    positions = {item: rank for rank, item in enumerate(ranking, 1)}
    hits = [min((positions[i] for i in gold if i in positions), default=None) for gold in q["gold_chunks"]]
    return {"ranks": hits, "found": sum(rank is not None for rank in hits),
            "all": q["eligible"] and all(rank is not None for rank in hits)}


def pool_for(q, dense, docs, depth, expansion, translated_dense):
    fused = shared.fuse(dense[:depth], q["keyword"])[:depth]
    if expansion:
        seed_docs = list(dict.fromkeys(docs[i] for i in dense[:expansion["dense_seed_depth"]]))
        seed_docs = seed_docs[:expansion["dense_seed_documents"]]
        by_doc = defaultdict(list)
        for candidate in dense:
            doc = docs[candidate]
            if doc in seed_docs and len(by_doc[doc]) < expansion["dense_per_document"]:
                by_doc[doc].append(candidate)
        fused += q["keyword"][:expansion["sparse_protected"]]
        fused += [i for doc in seed_docs for i in by_doc[doc]]
    if q.get("query_en"):
        # Keep the same bilingual route and frozen translated BM25 results.
        fused += q["keyword"][:20] + q["keyword_en"] + translated_dense[:len(q["vector_en"])]
    return list(dict.fromkeys(fused))


class Embedding:
    def __init__(self, model, device, max_tokens, batch):
        import torch
        from transformers import AutoModel, AutoTokenizer

        self.torch = torch
        self.device = device
        self.max_tokens = max_tokens
        self.batch = batch
        self.e5 = "multilingual-e5" in model.lower()
        self.qwen = "qwen3-embedding" in model.lower()
        self.bge = "bge-m3" in model.lower()
        if not (self.e5 or self.qwen or self.bge):
            raise ValueError("Embedding pooling is defined for multilingual E5, Qwen3 and BGE-M3")
        self.tokenizer = AutoTokenizer.from_pretrained(model, padding_side="left" if self.qwen else "right")
        dtype = torch.float32
        if device.startswith("cuda"):
            dtype = torch.bfloat16 if torch.cuda.is_bf16_supported() else torch.float16
        self.model = AutoModel.from_pretrained(model, torch_dtype=dtype).to(device).eval()
        self.revision = getattr(self.model.config, "_commit_hash", None)

    def encode(self, texts, query=False):
        import numpy as np
        from torch.nn.functional import normalize

        if self.e5:
            lead = "query: " if query else "passage: "
            texts = [lead + text for text in texts]
        elif self.qwen and query:
            texts = [f"Instruct: {QWEN_TASK}\nQuery: {text}" for text in texts]
        encoded = []
        with self.torch.inference_mode():
            for start in range(0, len(texts), self.batch):
                tokens = self.tokenizer(texts[start:start + self.batch], padding=True, truncation=True,
                                        max_length=self.max_tokens, return_tensors="pt").to(self.device)
                hidden = self.model(**tokens).last_hidden_state.float()
                if self.e5:
                    mask = tokens["attention_mask"].unsqueeze(-1)
                    vectors = (hidden * mask).sum(1) / mask.sum(1).clamp_min(1)
                else:
                    vectors = hidden[:, -1 if self.qwen else 0, :]
                encoded.append(normalize(vectors, dim=1).cpu().numpy())
        return np.concatenate(encoded, axis=0)


class Reranker:
    def __init__(self, model, device, max_tokens, batch):
        import torch
        from transformers import AutoModelForCausalLM, AutoModelForSequenceClassification, AutoTokenizer

        self.torch = torch
        self.device = device
        self.max_tokens = max_tokens
        self.batch = batch
        self.qwen = "qwen3-reranker" in model.lower()
        self.tokenizer = AutoTokenizer.from_pretrained(model, padding_side="left" if self.qwen else "right")
        cls = AutoModelForCausalLM if self.qwen else AutoModelForSequenceClassification
        dtype = torch.float32
        if device.startswith("cuda"):
            dtype = torch.bfloat16 if torch.cuda.is_bf16_supported() else torch.float16
        self.model = cls.from_pretrained(model, torch_dtype=dtype).to(device).eval()
        self.revision = getattr(self.model.config, "_commit_hash", None)
        if self.qwen:
            prefix = '<|im_start|>system\nJudge whether the Document meets the requirements based on the Query and the Instruct provided. Note that the answer can only be "yes" or "no".<|im_end|>\n<|im_start|>user\n'
            suffix = "<|im_end|>\n<|im_start|>assistant\n<think>\n\n</think>\n\n"
            self.prefix = self.tokenizer.encode(prefix, add_special_tokens=False)
            self.suffix = self.tokenizer.encode(suffix, add_special_tokens=False)
            self.yes = self.tokenizer.convert_tokens_to_ids("yes")
            self.no = self.tokenizer.convert_tokens_to_ids("no")

    def score(self, query, passages):
        scores = []
        with self.torch.inference_mode():
            for start in range(0, len(passages), self.batch):
                group = passages[start:start + self.batch]
                if self.qwen:
                    texts = [f"<Instruct>: {QWEN_RANK_TASK}\n<Query>: {query}\n<Document>: {doc}" for doc in group]
                    size = self.max_tokens - len(self.prefix) - len(self.suffix)
                    if size < 64:
                        raise ValueError("Token budget too small for the Qwen reranker prompt")
                    ids = self.tokenizer(texts, add_special_tokens=False, truncation=True, max_length=size)["input_ids"]
                    tokens = self.tokenizer.pad(
                        {"input_ids": [self.prefix + row + self.suffix for row in ids]},
                        padding=True, return_attention_mask=True, return_tensors="pt",
                    ).to(self.device)
                    logits = self.model(**tokens, use_cache=False).logits[:, -1, :].float()
                    values = logits[:, self.yes] - logits[:, self.no]
                else:
                    tokens = self.tokenizer([query] * len(group), group, padding=True, truncation=True,
                                            max_length=self.max_tokens, return_tensors="pt").to(self.device)
                    values = self.model(**tokens).logits.float().reshape(-1)
                scores.extend(values.cpu().tolist())
        if len(scores) != len(passages):
            raise ValueError("Unexpected reranker score shape")
        return scores


def evaluate(args):
    model = None
    if args.stage == "recall":
        import numpy as np

        model = Embedding(args.model, args.device, args.max_tokens, args.batch_size)
    elif args.stage == "rerank":
        model = Reranker(args.model, args.device, args.max_tokens, args.batch_size)
    results = []
    timings = {}
    for suite, chunks, questions, candidates, baseline in load_runs(args.suite):
        passages = [c["embedding_text"] for c in chunks]
        doc_names = [c["doc"] for c in chunks]
        if args.stage == "recall":
            started = time.perf_counter()
            matrix = model.encode(passages)
            indexing_seconds = time.perf_counter() - started
            texts = list(dict.fromkeys(text for q in questions for text in (q["query"], q.get("query_en")) if text))
            started = time.perf_counter()
            vectors = dict(zip(texts, model.encode(texts, query=True), strict=True))
            timings[suite] = {"passages": len(passages), "passage_embedding_seconds": indexing_seconds,
                              "query_variants": len(texts), "query_embedding_seconds": time.perf_counter() - started}
        for q in questions:
            contents = "".join(chunks[i]["text"] for gold in q["gold_chunks"] for i in gold)
            query_lang = "zh" if LANGUAGE.search(q["query"]) else "en"
            evidence_lang = "unknown" if not contents else "zh" if len(LANGUAGE.findall(contents)) >= 12 else "en"
            row = {"suite": suite, "id": q["id"], "group": q.get("group"), "critical": q.get("critical", False),
                   "query_lang": query_lang, "evidence_lang": evidence_lang, "eligible": q["eligible"],
                   "baseline_pool": measure(q, q["rrf"]), "baseline_dense10": measure(q, q["vector_full"], 10),
                   "baseline_dense20": measure(q, q["vector_full"], 20),
                   "baseline_dense50": measure(q, q["vector_full"], 50),
                   "baseline_top1": measure(q, q["baseline_rerank"], 1), "baseline_top5": measure(q, q["baseline_rerank"], 5),
                   "baseline_candidates": len(q["rrf"])}
            started = time.perf_counter()
            if args.stage == "recall":
                dense = np.argsort(-(matrix @ vectors[q["query"]]), kind="stable").tolist()
                english = np.argsort(-(matrix @ vectors[q["query_en"]]), kind="stable").tolist() if q.get("query_en") else []
                pool = pool_for(q, dense, doc_names, candidates["depth"], candidates.get("expansion"), english)
                row |= {"dense10": measure(q, dense, 10), "dense20": measure(q, dense, 20),
                        "dense50": measure(q, dense, 50), "pool": measure(q, pool), "candidate_ids": pool}
            elif args.stage == "rerank":
                pool = q["rrf"]
                scores = model.score(q["query"], [passages[i] for i in pool])
                order = sorted(range(len(scores)), key=lambda i: (-scores[i], i))
                ranking = [pool[i] for i in order]
                row |= {"top1": measure(q, ranking, 1), "top5": measure(q, ranking, 5),
                        "candidate_ids": pool, "ranking": ranking, "scores": scores}
            if model:
                row["rank_seconds"] = round(time.perf_counter() - started, 6)
            results.append(row)
        print(suite, len(questions), "questions", flush=True)
    args.out.parent.mkdir(parents=True, exist_ok=True)
    shared.save_json(args.out, {"stage": args.stage, "model": args.model, "max_tokens": args.max_tokens,
                               "revision": getattr(model, "revision", None), "timings": timings, "rows": results})
    for key in sorted({key for row in results for key in row if isinstance(row[key], dict)}):
        if isinstance(results[0].get(key), dict):
            print(key, sum(row[key]["all"] for row in results), "/", sum(row["eligible"] for row in results))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("stage", choices=("baseline", "recall", "rerank"))
    parser.add_argument("--suite", type=Path, required=True)
    parser.add_argument("--out", type=Path, required=True)
    parser.add_argument("--model")
    parser.add_argument("--device", default="cuda")
    parser.add_argument("--batch-size", type=int, default=8)
    parser.add_argument("--max-tokens", type=int, default=512)
    args = parser.parse_args()
    if args.stage != "baseline" and not args.model:
        parser.error("--model is required for model inference")
    evaluate(args)


if __name__ == "__main__":
    main()
