"""Apply the frozen offline acceptance criteria to an auditable run."""
import argparse
from collections import defaultdict
import hashlib
import importlib
import json
from pathlib import Path
import re

evidence_text = importlib.import_module("prepare-weknora-acceptance").evidence_text
REGRESSION_COUNTS = {"technical": 20, "legal": 48, "customs": 14}
GOLD_FIELDS = ("id", "query", "group", "critical", "evidence")


def read(path):
    return json.loads(path.read_text())


def normalized(text):
    return evidence_text(re.sub(r"(?m)^[ \t]*:[ \t]+", "", text))


def json_scope(text, pointer):
    start, end = 0, len(text)
    for depth, name in enumerate(pointer.split("/")[1:], 1):
        name = name.replace("~1", "/").replace("~0", "~")
        pattern = re.compile(r"(?m)^" + " " * (2 * depth) + re.escape(json.dumps(name)) + r":\s*")
        match = pattern.search(text, start, end)
        if match is None:
            raise ValueError(f"JSON pointer is absent from the parse: {pointer}")
        start, end = match.start(), json.JSONDecoder().raw_decode(text, match.end())[1]
    return start, end


def ranks(q, stage="rerank"):
    index = {chunk: rank for rank, chunk in enumerate(q[stage], 1)}
    return [min((index[i] for i in accepted if i in index), default=None) for accepted in q["gold_chunks"]]


def hit(values, k):
    return all(rank is not None and rank <= k for rank in values)


def checked_results(directory):
    results = read(directory / "results.json")
    payload = (directory / "candidates.json").read_bytes()
    if hashlib.sha256(payload).hexdigest() != results["candidate_hash"]:
        raise ValueError(f"Candidate hash changed: {directory}")
    if hashlib.sha256((directory / "chunks.json").read_bytes()).hexdigest() != results["snapshot_hash"]:
        raise ValueError(f"Chunk hash changed: {directory}")
    for frozen, actual in zip(json.loads(payload)["questions"], results["questions"], strict=True):
        pool = actual["rrf"]
        if (frozen["id"] != actual["id"] or frozen["rrf"] != pool or
                len(set(pool)) != len(pool) or sorted(pool) != sorted(actual["rerank"])):
            raise ValueError(f"Rerank changed the candidate set: {actual['id']}")
    return results["questions"]


def indexed(questions):
    entries = {q["id"]: q for q in questions}
    if len(entries) != len(questions):
        raise ValueError("Duplicate question IDs")
    return entries


def check_labels(expected, actual):
    if expected.keys() != actual.keys():
        raise ValueError("Question IDs differ from the frozen gold set")
    for qid, gold in expected.items():
        if not gold["evidence"] or any(not item["quote"].strip() for item in gold["evidence"]):
            raise ValueError(f"Question is missing marked evidence: {qid}")
        if any(gold.get(field) != actual[qid].get(field) for field in GOLD_FIELDS):
            raise ValueError(f"Question or evidence changed after freeze: {qid}")


def main():
    cli = argparse.ArgumentParser(description=__doc__)
    cli.add_argument("--run", type=Path, required=True)
    cli.add_argument("--previous", type=Path, required=True)
    cli.add_argument("--require-pass", action="store_true", help="Exit 1 when any offline gate fails")
    args = cli.parse_args()
    base = args.run / "holdout-base"
    holdout = args.run / "holdout"
    parse_report = read(base / "parse-checks.json")
    checks = parse_report["checks"]
    chunks = read(holdout / "chunks.json")["chunks"]
    parsed = {p.stem: p.read_text() for p in (base / "corpus").glob("*.md")}
    questions = checked_results(holdout)
    freeze = args.run / "freeze"
    manifest = read(freeze / "manifest.json")
    for file in ("criteria.md", "gold.jsonl", "sources.json"):
        if hashlib.sha256((freeze / file).read_bytes()).hexdigest() != manifest["artifacts"][file]:
            raise ValueError(f"Frozen acceptance input changed: {file}")
    gold = indexed([json.loads(line) for line in (freeze / "gold.jsonl").read_text().splitlines()])
    parse_questions = indexed(parse_report["questions"])
    check_labels(gold, indexed(questions))
    check_labels(gold, parse_questions)
    sources = read(freeze / "sources.json")
    if parsed.keys() != {s["id"] for s in sources}:
        raise ValueError("Parsed files differ from the frozen source inventory")
    details = []
    domains = defaultdict(list)
    for q in questions:
        located, matching = [], []
        locators = parse_questions[q["id"]]["page_locator_present"]
        for item, page_found in zip(q["evidence"], locators, strict=True):
            doc, quote = item["doc"], normalized(item["quote"])
            text = parsed[doc]
            start, end = json_scope(text, item["section"]) if item.get("section", "").startswith("/") else (0, len(text))
            located.append(quote in normalized(text[start:end]) and ("page" not in item or page_found is True))
            matching.append([idx for idx, chunk in enumerate(chunks)
                             if chunk["doc"] == doc and chunk["start"] < end and chunk["end"] > start
                             and quote in normalized(text[max(start, chunk["start"]):min(end, chunk["end"])])])
        q["gold_chunks"] = matching
        row = {"id": q["id"], "group": q["group"], "critical": q.get("critical", False),
               "parse": located, "locator": locators, "intact": [bool(x) for x in matching],
               "base": ranks(q, "rrf_base"), "expanded": ranks(q, "rrf"), "rerank": ranks(q)}
        domains[q["group"]].append(row)
        details.append(row)

    regression = {}
    for suite, expected_size in REGRESSION_COUNTS.items():
        directory = args.run / f"regression-{suite}"
        current = checked_results(directory)
        baseline = read(args.previous / suite / "mmarco.json")
        if hashlib.sha256((directory / "chunks.json").read_bytes()).hexdigest() != baseline["snapshot_hash"]:
            raise ValueError(f"Regression chunks changed: {suite}")
        def include(q):
            return suite != "customs" or q["domain"] == "报关"

        current = [q for q in current if include(q)]
        previous = indexed([q for q in baseline["questions"] if include(q)])
        if len(current) != expected_size or indexed(current).keys() != previous.keys():
            raise ValueError(f"Regression question set changed: {suite}")
        for q in current:
            if any(q.get(key) != previous[q["id"]].get(key) for key in ("query", "gold_chunks")):
                raise ValueError(f"Regression question or evidence changed: {suite}/{q['id']}")
        previous_ranks = [ranks(previous[q["id"]]) for q in current]
        current_ranks = [ranks(q) for q in current]
        regression[suite] = {
            "questions": len(current),
            "changed_ranks": [q["id"] for q, a, b in zip(current, previous_ranks, current_ranks) if a != b],
            "dropped_top5": [q["id"] for q, a, b in zip(current, previous_ranks, current_ranks)
                             if hit(a, 5) and not hit(b, 5)],
            "top1": sum(hit(r, 1) for r in current_ranks),
            "top5": sum(hit(r, 5) for r in current_ranks),
        }

    critical = [r for r in details if r["critical"]]
    evidence_count = sum(len(r["parse"]) for r in details)
    parse_count = sum(sum(r["parse"]) for r in details)
    intact_count = sum(sum(r["intact"]) for r in details)
    candidate_count = sum(all(rank is not None for rank in r["expanded"]) for r in details)
    top1 = sum(hit(r["rerank"], 1) for r in details)
    top5 = sum(hit(r["rerank"], 5) for r in details)
    per_domain = {name: [sum(hit(r["rerank"], k) for r in rows) for k in (1, 5)] + [len(rows)]
                  for name, rows in domains.items()}
    gates = {
        "sample_size_and_formats": len(details) >= 20 and len(parsed) >= 5
            and {s["format"].lower() for s in sources} >= {"pdf", "html", "json", "md"},
        "parse": parse_count / evidence_count >= .95 and all(all(r["parse"]) and False not in r["locator"] for r in critical)
            and all(checks.get(f"{s['id']}_json_roundtrip") is True for s in sources if s["format"] == "json"),
        "chunk": intact_count / evidence_count >= .95 and all(all(r["intact"]) for r in critical)
            and all(checks.get(f"{s['id']}_uncovered_nonspace") == 0 for s in sources),
        "pool": candidate_count / len(details) >= .95
            and all(all(rank is not None for rank in r["expanded"]) for r in critical),
        "ranking": top5 / len(details) >= .8 and all(v[1] / v[2] >= .6 for v in per_domain.values())
            and all(hit(r["rerank"], 5) for r in critical),
        "regression": all(not row["dropped_top5"] for row in regression.values()),
    }
    report = {"pass": all(gates.values()), "gates": gates, "parse": [parse_count, evidence_count],
              "intact": [intact_count, evidence_count], "candidate": [candidate_count, len(details)],
              "top1": top1, "top5": top5, "domains": per_domain, "questions": details, "regression": regression}
    print(json.dumps(report, ensure_ascii=False, indent=2))
    return int(args.require_pass and not report["pass"])


if __name__ == "__main__":
    raise SystemExit(main())
