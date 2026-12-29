"""Build independent acceptance candidates from a frozen WeKnora evaluator."""
import argparse
import hashlib
import importlib
import json
from pathlib import Path
import re
import subprocess
import sys
import unicodedata

import numpy as np

from docreader.parser import Parser

# Keep code spans literal. For inline text links, only the Markdown label is
# evidence. The target and tooltip are not part of the rendered prose.
INLINE_EVIDENCE = re.compile(r"""
    (?P<code>`+[^`]*?`+)
    |
    (?<![\\!])\[(?P<label>(?:\\.|[^\[\]\\])*)\]\(
        (?:<[^<>\r\n]*>|(?:\\.|[^\s()\\]|\((?:\\.|[^()\\])*\))*)
        (?:\s+(?:"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'))?
        [ \t]*\)
""", re.VERBOSE)


def sha(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def evidence_text(text):
    text = INLINE_EVIDENCE.sub(lambda match: match["label"] if match["code"] is None else match[0], text)
    text = unicodedata.normalize("NFKC", text).casefold()
    text = text.translate(str.maketrans("", "", "*`|\\\u00ad\ufffe"))
    text = text.replace("“", '"').replace("”", '"').replace("−", "-").replace("–", "-")
    return re.sub(r"\s+", "", text)


def main():
    cli = argparse.ArgumentParser(description=__doc__)
    cli.add_argument("--freeze", type=Path, required=True)
    cli.add_argument("--raw", type=Path, required=True)
    cli.add_argument("--out", type=Path, required=True)
    cli.add_argument("--embedding-url", default="http://127.0.0.1:11435/v1")
    args = cli.parse_args()
    sys.path.insert(0, str(args.freeze.resolve()))
    prepare = importlib.import_module("prepare-professional-chunk-eval").prepare
    runner = importlib.import_module("evaluate-professional-retrieval")
    embedder = importlib.import_module("evaluate-legal-chunks").Embedder

    manifest = runner.read_json(args.freeze / "manifest.json")
    for name, expected in manifest["artifacts"].items():
        if sha(args.freeze / name) != expected:
            raise ValueError(f"Frozen artifact changed: {name}")
    parser = Parser()
    gold = [json.loads(line) for line in (args.freeze / "gold.jsonl").read_text().splitlines()]
    sources = runner.read_json(args.freeze / "sources.json")
    args.out.mkdir(parents=True, exist_ok=True)
    parsed_dir = args.out / "corpus"
    parsed_dir.mkdir(exist_ok=True)
    binary = str((args.freeze / "weknora-chunk-eval").resolve())
    documents, pages, checks, chunks = {}, {}, {}, []
    for source in sources:
        doc, fmt = source["id"], source["format"]
        name = f"{doc}.{fmt}"
        path = args.raw / name
        if sha(path) != manifest["raw"][name]:
            raise ValueError(f"Frozen original changed: {name}")
        data, _ = prepare(source, path.read_bytes())
        if fmt in ("pdf", "html"):
            parsed = parser.parse_file(name, fmt, data)
            text = parsed.content
            first = source.get("pages", [1])[0]
            for block in parsed.source_blocks or []:
                locator = block["locator"]
                if "page" in locator:
                    page = locator["page"] + first - 1
                    pages.setdefault((doc, page), []).append(text[block["start"]:block["end"]])
        else:
            text = subprocess.run([binary, "-parse-format", fmt], input=data,
                                  capture_output=True, check=True).stdout.decode()
        if fmt == "json":
            payload = text.split("`" * 3 + "json\n", 1)[1].rsplit("`" * 3, 1)[0]
            checks[f"{doc}_json_roundtrip"] = json.loads(payload) == json.loads(data)
        text = text.replace("\r\n", "\n").replace("\r", "\n").strip("\n") + "\n"
        documents[doc] = evidence_text(text)
        (parsed_dir / f"{doc}.md").write_text(text)
        output = subprocess.run([binary, "-strategy", "auto", "-size", "512", "-overlap", "80"],
                                input=text, text=True, capture_output=True, check=True)
        coverage = [False] * len(text)
        for row in json.loads(output.stdout)["chunks"]:
            start, end = row["start"], row["end"]
            if text[start:end] != row["text"] or len(row["embedding_text"]) > 512:
                raise ValueError(f"Chunk integrity or budget failure: {doc} at {start}")
            coverage[start:end] = [True] * (end - start)
            chunks.append(dict(row, doc=doc))
        checks[f"{doc}_uncovered_nonspace"] = sum(not ch.isspace() and not ok for ch, ok in zip(text, coverage))
        print(doc, len(text), "parsed", flush=True)

    chunk_texts = [evidence_text(row["text"]) for row in chunks]
    for q in gold:
        q["parse_present"] = []
        q["page_locator_present"] = []
        q["gold_chunks"] = []
        for item in q["evidence"]:
            doc, quote = item["doc"], evidence_text(item["quote"])
            q["parse_present"].append(quote in documents[doc])
            q["page_locator_present"].append(quote in evidence_text("\n".join(pages.get((doc, item["page"]), [])))
                                              if "page" in item else None)
            q["gold_chunks"].append([i for i, row in enumerate(chunks) if row["doc"] == doc and quote in chunk_texts[i]])
    runner.save_json(args.out / "parse-checks.json", {"checks": checks, "questions": gold})
    runner.save_json(args.out / "chunks.json", {"chunks": chunks, "source_hashes": manifest["raw"]})
    embed = embedder(args.embedding_url, manifest["ranking"]["embedding_model"])
    vectors = embed.encode([row["embedding_text"] for row in chunks], "passage")
    query_vectors = embed.encode([q["query"] for q in gold], "query")
    for q, vector, keyword in zip(gold, query_vectors, runner.keywords(chunks, gold, 50), strict=True):
        ranking = np.argsort(-(vectors @ vector), kind="stable").tolist()
        q["vector_full"], q["vector"], q["keyword"] = ranking, ranking[:50], keyword
        q["rrf_full"] = runner.fuse(q["vector"], keyword)
        q["rrf"] = q["rrf_full"][:50]
    runner.save_json(args.out / "candidates.json", {"questions": gold, "depth": 50,
                     "embedding_model": embed.model, "snapshot_hash": sha(args.out / "chunks.json")})


if __name__ == "__main__":
    main()
