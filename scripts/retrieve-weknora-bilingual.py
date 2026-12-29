"""Add cross-language retrieval and preserve corroborated early evidence."""
import argparse
from collections import defaultdict
import hashlib
import importlib
from pathlib import Path
import re
import shutil
import sqlite3

import numpy as np

shared = importlib.import_module("evaluate-professional-retrieval")
STOP = set("a an the and or to of for from at by in on is are was were what which how when does do can be been it its this that according document text says".split())


def digest(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def translate(queries, folder):
    import onnxruntime as ort
    from transformers import MarianTokenizer

    options = ort.SessionOptions()
    options.intra_op_num_threads = 3
    options.inter_op_num_threads = 1
    paths = [folder / "onnx" / f"{kind}_model_quantized.onnx" for kind in ("encoder", "decoder")]
    encoder, decoder = [ort.InferenceSession(str(p), sess_options=options, providers=["CPUExecutionProvider"]) for p in paths]
    tokenizer = MarianTokenizer.from_pretrained(folder, local_files_only=True)
    config = shared.read_json(folder / "config.json")
    pad, eos = config["pad_token_id"], config["eos_token_id"]
    output = []
    for start in range(0, len(queries), 8):
        group = queries[start:start+8]
        tokens = tokenizer(group, padding=True, truncation=True, max_length=128, return_tensors="np")
        ids, mask = tokens["input_ids"], tokens["attention_mask"]
        hidden = encoder.run(None, {"input_ids": ids, "attention_mask": mask})[0]
        generated = np.full((len(group), 1), config["decoder_start_token_id"], dtype=np.int64)
        finished = np.zeros(len(group), dtype=bool)
        for _ in range(64):
            logits = decoder.run(["logits"], {"input_ids": generated,
                "encoder_attention_mask": mask, "encoder_hidden_states": hidden})[0]
            token = logits[:, -1].argmax(axis=1)
            token[finished] = pad
            generated = np.column_stack((generated, token))
            finished |= token == eos
            if finished.all():
                break
        output.extend(tokenizer.batch_decode(generated[:, 1:].tolist(), skip_special_tokens=True))
    return output


def english_keywords(chunks, queries):
    with sqlite3.connect(":memory:") as db:
        db.execute("CREATE VIRTUAL TABLE texts USING fts5(content, tokenize='porter unicode61')")
        db.executemany("INSERT INTO texts (rowid, content) VALUES (?, ?)",
                       ((i+1, row["embedding_text"]) for i, row in enumerate(chunks)))
        for sentence in queries:
            words = list(dict.fromkeys(w for w in re.findall(r"[A-Za-z0-9]+", sentence.casefold())
                                       if len(w) > 1 and w not in STOP))
            sql = "SELECT rowid FROM texts WHERE texts MATCH ? ORDER BY bm25(texts), rowid LIMIT 24"
            yield [rowid-1 for rowid, in db.execute(sql, (" OR ".join(f'"{w}"' for w in words),))] if words else []


def prepare(args):
    source = args.previous
    data = shared.read_json(source / "candidates.json")
    chunk_file = source / "chunks.json"
    if digest(chunk_file) != data["snapshot_hash"]:
        raise ValueError("Frozen chunks do not match candidates")
    chunks = shared.read_json(chunk_file)["chunks"]
    counts = defaultdict(lambda: [0, 0])
    for row in chunks:
        count = counts[row["doc"]]
        count[0] += sum(char.isascii() and char.isalpha() for char in row["text"])
        count[1] += sum(len(m.group()) for m in shared.HAN.finditer(row["text"]))
    latin_docs = sum(latin >= 5 * max(1, han) for latin, han in counts.values())
    eligible = [q for q in data["questions"] if shared.HAN.search(q["query"])] if latin_docs >= .8 * len(counts) else []
    translations = translate([q["query"] for q in eligible], args.translation_model) if eligible else []
    if eligible:
        engine = importlib.import_module("evaluate-legal-chunks").Embedder(args.embedding_url, data["embedding_model"])
        chunk_vectors = engine.encode([c["embedding_text"] for c in chunks], "passage")
        english_vectors = engine.encode(translations, "query")
        for q, query, vector, keyword in zip(eligible, translations, english_vectors,
                                              english_keywords(chunks, translations), strict=True):
            vector_rank = np.argsort(-(chunk_vectors @ vector), kind="stable")[:24].tolist()
            q["query_en"] = query
            q["rc1_pool"] = q["rrf"]
            q["keyword_en"] = keyword
            q["vector_en"] = vector_rank
            q["protected"] = [idx for idx in q["vector_full"][:3] if idx in q["keyword"][:8]]
            q["rrf"] = list(dict.fromkeys([*q["rrf"], *q["keyword"][:20], *keyword, *vector_rank]))
    data["bilingual_retrieval"] = {"latin_docs": latin_docs, "documents": len(counts), "processed": len(eligible)}
    args.out.mkdir(parents=True, exist_ok=True)
    shutil.copyfile(chunk_file, args.out / "chunks.json")
    shared.save_json(args.out / "candidates.json", data)


def protect(args):
    path = args.out / "results.json"
    run = shared.read_json(path)
    if digest(args.out / "candidates.json") != run["candidate_hash"]:
        raise ValueError("Candidate set differs from the scored input")
    for q in run["questions"]:
        protected = q.get("protected", [])
        q["model_rerank"] = q["rerank"]
        q["rerank"] = list(dict.fromkeys([*protected, *q["rerank"]]))
    shared.save_json(path, run)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("phase", choices=("prepare", "protect"))
    parser.add_argument("--previous", type=Path)
    parser.add_argument("--out", type=Path, required=True)
    parser.add_argument("--translation-model", type=Path)
    parser.add_argument("--embedding-url", default="http://127.0.0.1:11435/v1")
    args = parser.parse_args()
    if args.phase == "prepare" and not (args.previous and args.translation_model):
        parser.error("prepare requires both previous and translation-model")
    {"prepare": prepare, "protect": protect}[args.phase](args)


if __name__ == "__main__":
    main()
