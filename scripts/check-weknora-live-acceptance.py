"""Check frozen evidence against responses captured from an isolated WeKnora instance."""

import argparse
import importlib
import json
from pathlib import Path

normalized = importlib.import_module("summarize-weknora-acceptance").normalized


def evidence_rank(evidence, source, smoke, results):
    filename = source["id"] + "." + source["format"]
    uploaded = smoke["uploads"].get(filename)
    if not uploaded or smoke["published"].get(filename) != "published":
        return None
    page = evidence.get("page")
    if page is not None:
        page -= source.get("pages", [1])[0] - 1
    quote = normalized(evidence["quote"])
    return next(
        (rank for rank, chunk in enumerate(results, 1)
         if chunk["knowledge_id"] == uploaded
         and (page is None or any(loc.get("page") == page for loc in chunk.get("source_locators", [])))
         and quote in normalized(chunk["content"])),
        None,
    )


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--freeze", required=True, type=Path)
    parser.add_argument("--responses", required=True, type=Path)
    parser.add_argument("--questions", nargs="+", required=True, help="IDs from the frozen gold set")
    args = parser.parse_args()
    sources = {s["id"]: s for s in json.loads((args.freeze / "sources.json").read_text())}
    gold = {q["id"]: q for q in map(json.loads, (args.freeze / "gold.jsonl").read_text().splitlines())}
    smoke = json.loads(args.responses.read_text())
    if smoke.get("error"):
        raise ValueError(smoke["error"])
    questions = []
    for qid in args.questions:
        response = smoke["retrieval"].get(f"{qid}-after-review", {})
        ranks = [evidence_rank(item, sources[item["doc"]], smoke, response.get("data") or [])
                 for item in gold[qid]["evidence"]]
        questions.append({"id": qid, "ranks": ranks, "top5": bool(ranks) and all(
            rank is not None and rank <= 5 for rank in ranks)})
    passed = all(q["top5"] for q in questions)
    print(json.dumps({"pass": passed, "questions": questions}, ensure_ascii=False, indent=2))
    return int(not passed)


if __name__ == "__main__":
    raise SystemExit(main())
