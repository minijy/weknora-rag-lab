#!/usr/bin/env python3
"""Replay immutable ordinary-QA reference lists through CPU cross-encoders."""
import argparse
import hashlib
import json
import math
import re
import time
import unicodedata
from pathlib import Path


def normalize(text):
    text = re.sub(r"\[([^\[\]]+)\]\([^()\n]*\)", r"\1", text)
    text = unicodedata.normalize("NFKC", text).casefold().replace("’", "'")
    return "".join(c for c in text if not c.isspace() and c not in "`*_<>")

def matches(chunk, evidence, sources):
    if chunk["knowledge_id"] != sources[evidence["doc"]]["id"]:
        return False
    locator = evidence["locator"]
    if isinstance(locator, int) and not any(x.get("page") == locator for x in chunk.get("source_locators", [])):
        return False
    text = normalize(chunk["content"])
    return all(normalize(token) in text for token in evidence["anchors"])

def measure(gold, candidates, sources, order, latency):
    ranks = [next((rank for rank, i in enumerate(order, 1)
                   if matches(candidates[i], ev, sources)), None) for ev in gold["evidence"]]
    return dict(id=gold["id"], language=gold["language"], group=gold["group"], critical=gold["critical"],
                expected_abstain=gold["expected_abstain"], pool=len(candidates), evidence_ranks=ranks,
                top5=bool(ranks) and all(r is not None and r <= 5 for r in ranks), ms=latency,
                order=[candidates[i]["id"] for i in order])

def create_scorer(encoder_type, path, threads):
    import numpy as np
    from transformers import AutoTokenizer
    tokenizer = AutoTokenizer.from_pretrained(path, local_files_only=True)
    engine = Path(path)
    if encoder_type == "onnx":
        import onnxruntime as ort
        options = ort.SessionOptions()
        options.intra_op_num_threads = threads
        options.inter_op_num_threads = 1
        weights, = (engine / "onnx").glob("*.onnx")
        session = ort.InferenceSession(str(weights), sess_options=options, providers=["CPUExecutionProvider"])
        names = [value.name for value in session.get_inputs()]
        def infer(q, texts):
            batch = tokenizer([q] * len(texts), texts, max_length=512, padding=True,
                              truncation=True, return_tensors="np")
            return session.run(None, {name: batch[name].astype(np.int64) for name in names})[0].reshape(-1)
    else:
        import torch
        from transformers import AutoModelForSequenceClassification
        torch.set_num_threads(threads)
        weights = engine / "model.safetensors"
        model = AutoModelForSequenceClassification.from_pretrained(path, local_files_only=True).eval()
        def infer(q, texts):
            batch = tokenizer([q] * len(texts), texts, max_length=512, padding=True,
                              truncation=True, return_tensors="pt")
            with torch.inference_mode():
                return model(**batch).logits.reshape(-1).numpy()
    def score(q, docs):
        scores = np.concatenate([infer(q, docs[i:i+4]) for i in range(0, len(docs), 4)]) if docs else np.array([])
        if len(scores) != len(docs) or not np.isfinite(scores).all():
            raise ValueError("Invalid reranker output")
        return sorted(range(len(docs)), key=lambda i: -scores[i])
    with weights.open("rb") as input_file:
        digest = hashlib.file_digest(input_file, "sha256").hexdigest()
    return score, digest

def main():
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument("--freeze", type=Path, required=True)
    ap.add_argument("--run", type=Path, required=True)
    ap.add_argument("--model", action="append", nargs=3, metavar=("NAME", "ENGINE", "LOCAL_PATH"), required=True)
    ap.add_argument("--output", type=Path, required=True)
    ap.add_argument("--threads", type=int, default=2)
    args=ap.parse_args()
    if args.threads < 1:
        ap.error("Threads must be positive")
    outputs = {}
    data = []
    for entry in (args.freeze / "SHA256SUMS").read_text().splitlines():
        expected, name = entry.split()
        if name not in {"gold.jsonl", "sources.json"} or hashlib.sha256((args.freeze / name).read_bytes()).hexdigest() != expected:
            raise ValueError(f"Frozen manifest does not match: {name}")
    sources = json.loads((args.run / "run.json").read_text())["documents"]
    wire = []
    for line in (args.freeze/"gold.jsonl").read_text().splitlines():
        gold = json.loads(line)
        raw_file = args.run/(gold["id"]+".messages.json")
        raw = raw_file.read_bytes()
        wire.append(hashlib.sha256(raw).hexdigest())
        answer = next(x for x in json.loads(raw)["data"] if x["role"]=="assistant")
        refs = answer.get("knowledge_references") or []
        if len(refs) > 30 or len({ref["id"] for ref in refs}) != len(refs):
            raise ValueError(f"Unexpected reference pool for {gold['id']}")
        data.append((gold, refs))
    for name, engine, path in [("unchanged", "baseline", ""), *args.model]:
        if engine not in {"baseline", "onnx", "torch"}:
            raise ValueError(f"Unknown engine {engine}")
        if name in outputs:
            raise ValueError(f"Repeated model {name}")
        if engine == "baseline":
            scorer, digest = lambda q, docs: list(range(len(docs))), None
        else:
            scorer, digest = create_scorer(engine, path, args.threads)
            scorer("Model warm-up", ["Independent evidence paragraph."])
        rows=[]
        for gold, candidates in data:
            start=time.perf_counter()
            order=scorer(gold["question"], [item["content"] for item in candidates])
            rows.append(measure(gold,candidates,sources,order,round((time.perf_counter()-start)*1e3,1)))
        answerable=[x for x in rows if not x["expected_abstain"]]
        latencies=sorted(x["ms"] for x in rows)
        hit=sum(x["top5"] for x in answerable)
        p95=latencies[math.ceil(.95*len(latencies))-1]
        covered = sum(all(rank is not None for rank in x["evidence_ranks"]) for x in answerable)
        outputs[name]=dict(weight_sha256=digest, engine=engine, top5=hit, answerable=len(answerable),
                           pool_complete=covered, p95_ms=p95, rows=rows)
        print(name,hit,len(answerable),p95,flush=True)
    run=dict(run=str(args.run), freeze_gold_sha256=hashlib.sha256((args.freeze/"gold.jsonl").read_bytes()).hexdigest(),
             input_sha256=hashlib.sha256("".join(wire).encode()).hexdigest(), threads=args.threads,
             max_tokens=512, batch_size=4, models=outputs)
    with args.output.open("x") as file:
        json.dump(run,file,ensure_ascii=False,indent=2)
        file.write("\n")

if __name__=="__main__":
    main()
