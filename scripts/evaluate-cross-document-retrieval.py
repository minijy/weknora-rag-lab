"""Evaluate scoped subqueries on the frozen professional retrieval benchmark."""
import argparse
from collections import defaultdict
import importlib
from itertools import zip_longest
from pathlib import Path
import re
import shutil
from statistics import fmean

replay = importlib.import_module("evaluate-professional-retrieval")
summary = importlib.import_module("summarize-professional-retrieval")

# Corpus aliases are drawn from document titles and the way users refer to
# their publication sources. The planner only receives the query string.
ALIASES = {
    "customs_guide": re.compile(r"海关办事网页|办事网页|办事指南"),
    "customs_rules": re.compile(r"海关总署令|总署令|申报管理规定"),
    "robots_rfc": re.compile(r"\bRFC\s*9309\b|\brobots(?:\.txt)?\b", re.I),
    "csv_rfc": re.compile(r"\bRFC\s*4180\b|\bCSV\b", re.I),
}
SEPARATOR = re.compile(r"[，、,；;]|和|以及|\band\b", re.I)


def plan(query):
    matches = defaultdict(list)
    for doc, pattern in ALIASES.items():
        matches[doc].extend(pattern.finditer(query))
    sources = sorted([(doc, found) for doc, found in matches.items() if found],
                     key=lambda item: item[1][0].start())
    if len(sources) != 2:
        return []
    (first, left), (second, right) = sources
    if left[-1].end() > right[0].start():
        return []
    separators = list(SEPARATOR.finditer(query, left[-1].end(), right[0].start()))
    if not separators:
        return []
    boundary = separators[-1]
    a = query[:boundary.start()].strip(" ，、,；;。")
    b = query[boundary.end():].strip(" ，、,；;。")
    if not a or not b:
        return []
    return [{"doc": first, "query": a}, {"doc": second, "query": b}]


def prepare(args):
    import numpy as np

    data = replay.read_json(args.prior / "results.json")
    source = args.prior / "chunks.json"
    if replay.sha(source.read_bytes()) != data["snapshot_hash"]:
        raise ValueError("Previous result refers to a different snapshot")
    shutil.copyfile(source, args.out / "chunks.json")
    chunks = replay.read_json(source)["chunks"]
    branches = []
    for q in data["questions"]:
        for i, branch in enumerate(plan(q["query"]), 1):
            branches.append(dict(branch, id=f"{q['id']}/{i}"))

    # The benchmark assertions happen after planning and never supply doc
    # names, target answers or evidence to the split/search operations.
    expected = {q["id"] for q in data["questions"] if len({e["doc"] for e in q["evidence"]}) > 1}
    if {b["id"].rsplit("/", 1)[0] for b in branches} != expected:
        raise ValueError("Planning did not separate the benchmark routes")

    embedder = importlib.import_module("evaluate-legal-chunks").Embedder(args.embedding_url, data["embedding_model"])
    vectors = embedder.encode([c["embedding_text"] for c in chunks], "passage")
    queries = embedder.encode([b["query"] for b in branches], "query")
    for branch, qvector in zip(branches, queries, strict=True):
        indices = [i for i, chunk in enumerate(chunks) if chunk["doc"] == branch["doc"]]
        local_chunks = [chunks[i] for i in indices]
        scores = vectors[indices] @ qvector
        vector = [indices[i] for i in np.argsort(-scores, kind="stable")[:data["depth"]]]
        key_local = next(replay.keywords(local_chunks, [branch], data["depth"]))
        keyword = [indices[i] for i in key_local]
        branch.update(vector=vector, keyword=keyword, rrf=replay.fuse(vector, keyword)[:data["depth"]])
    replay.save_json(args.out / "candidates.json", {
        "embedding_model": data["embedding_model"], "snapshot_hash": data["snapshot_hash"],
        "depth": data["depth"], "questions": branches,
    })
    single_dir = args.out / "single-replay"
    single_dir.mkdir(exist_ok=True)
    single = replay.read_json(args.prior / "candidates.json")
    if single["snapshot_hash"] != data["snapshot_hash"]:
        raise ValueError("Previous candidates refer to a different snapshot")
    single["questions"] = [q for q in single["questions"] if not plan(q["query"])]
    shutil.copyfile(source, single_dir / "chunks.json")
    replay.save_json(single_dir / "candidates.json", single)
    print(f"Prepared {len(branches)} subqueries and {len(single['questions'])} single-document replays.", flush=True)


def interleave(branches, k):
    seen, out = set(), []
    for row in zip_longest(*branches):
        for idx in row:
            if idx is not None and idx not in seen:
                seen.add(idx)
                out.append(idx)
            if len(out) == k:
                return out
    return out


def fmt(values):
    return " / ".join(str(v) if v is not None else "—" for v in values)


def complete(values):
    return all(v is not None and v <= 5 for v in values)


def results(args):
    before = replay.read_json(args.prior / "results.json")
    after = replay.read_json(args.out / "results.json")
    if any(before[k] != after[k] for k in ("snapshot_hash", "reranker_revision", "depth", "embedding_model", "reranker_max_tokens")):
        raise ValueError("Retrieval comparison parameters changed")
    single_replay = replay.read_json(args.single_replay) if args.single_replay else None
    if single_replay and any(before[k] != single_replay[k] for k in ("snapshot_hash", "reranker_revision", "depth", "embedding_model", "reranker_max_tokens")):
        raise ValueError("Single-document replay parameters changed")
    single_results = {q["id"]: q for q in single_replay["questions"]} if single_replay else {}
    subgroup = defaultdict(list)
    for b in after["questions"]:
        subgroup[b["id"].rsplit("/", 1)[0]].append(b)
    audit = []
    for q in before["questions"]:
        a = subgroup.get(q["id"], [])
        matches = plan(q["query"])
        if [(x["doc"], x["query"]) for x in a] != [(x["doc"], x["query"]) for x in matches]:
            raise ValueError(f"Subquery outcomes disagree with the router for {q['id']}")
        baseline_ranks = [summary.ranks(q[s], q["gold_chunks"]) for s in ("vector", "rrf", "rerank")]
        full_match = None
        if a:
            merged = interleave([b["rerank"] for b in a], 5)
            # The cross-encoder scores one query and one block independently.
            # Filter its scores to test a total pool no larger than the baseline.
            equal_budget = []
            for i, branch in enumerate(a):
                quota = before["depth"] // len(a) + (i < before["depth"] % len(a))
                admitted = set(branch["rrf"][:quota])
                equal_budget.append([idx for idx in branch["rerank"] if idx in admitted])
            matched_budget = summary.ranks(interleave(equal_budget, 5), q["gold_chunks"])
        else:
            if single_replay:
                replayed = single_results[q["id"]]
                if any(q[s] != replayed[s] for s in ("vector", "keyword", "rrf")):
                    raise ValueError(f"Single-document candidates changed on {q['id']}")
                merged = replayed["rerank"][:5]
                full_match = q["rerank"] == replayed["rerank"]
            else:
                merged = q["rerank"][:5]
            matched_budget = []
        new_ranks = summary.ranks(merged, q["gold_chunks"])
        branch_ranks = []
        for b in a:
            positions = [i for i, e in enumerate(q["evidence"]) if e["doc"] == b["doc"]]
            evidence = [q["gold_chunks"][i] for i in positions]
            branch_ranks.append({**b, "evidence_ids": [i+1 for i in positions],
                                 "evidence_ranks": {s: summary.ranks(b[s], evidence)
                                                    for s in ("vector", "keyword", "rrf", "rerank")}})
        audit.append(dict(id=q["id"], domain=q["domain"], type=q["type"], query=q["query"],
                          evidence=q["evidence"], baseline=baseline_ranks, merged=merged,
                          baseline_top5=q["rerank"][:5], evidence_ranks=new_ranks,
                          matched_budget_ranks=matched_budget, full_ranking_match=full_match, branches=branch_ranks))
    cross = [q for q in audit if q["branches"]]
    ordinary = [q for q in audit if not q["branches"]]
    replay.save_json(args.out / "comparison.json", {
        "snapshot_hash": before["snapshot_hash"], "cross": cross, "single": ordinary,
    })
    table = [
        "# 跨文档问题分路检索复测", "",
        f"沿用 4 份报关和技术规范资料、{before['chunks']} 个固定切片、{len(audit)} 道原题以及同一向量和重排模型。"
        "子问题通过原问题里的文档别名和连接词确定。每路在对应文档内跑向量、关键词、RRF 和重排。"
        "全局前五按两路交替取块并去重，首路取三席，次路取两席。每路候选上限为 50。"
        "另按每路最多 25 块筛选同一批模型分数，总重排预算上限与原方法的 50 块一致。", "",
        "## 跨文档逐题", "",
        "| 领域与题号 | 原纯向量 | 原融合 | 原融合加重排 | 分路合并 | 同预算分路 | 前五找齐 |",
        "|---|---:|---:|---:|---:|---:|---|",
    ]
    for q in cross:
        table.append("| " + " | ".join([q["domain"]+" "+q["id"], *[fmt(x) for x in q["baseline"]],
                                      fmt(q["evidence_ranks"]), fmt(q["matched_budget_ranks"]),
                                      "是" if complete(q["evidence_ranks"]) else "否"]) + " |")
    table += ["", "表内数字是各证据首次命中的排名，按原标注顺序。— 表示超出该列输出范围。",
              "按前五找齐两段证据计算，基线纯向量、融合、融合加重排分别命中 "
              + "、".join(f"{sum(complete(q['baseline'][i]) for q in cross)}/{len(cross)}" for i in range(3))
              + f"，分路合并为 {sum(complete(q['evidence_ranks']) for q in cross)}/{len(cross)}，"
              + f"总候选预算与基线一致时为 {sum(complete(q['matched_budget_ranks']) for q in cross)}/{len(cross)}。",
              "", "### 规划和分路", "",
              "| 题号 | 文档 | 子问题 | 对应证据的向量 / 关键词 / 融合 / 重排名次 |",
              "|---|---|---|---|"]
    for q in cross:
        for b in q["branches"]:
            vals = [fmt(b["evidence_ranks"][stage]) for stage in ("vector", "keyword", "rrf", "rerank")]
            table.append("| " + " | ".join([q["id"], b["doc"], summary.escape(b["query"]), " / ".join(vals)]) + " |")
    table += ["", "## 单文档回归", "",
              "| 领域 | 题数 | 前五名单一致题数 | Recall@5 原重排 → 路由版 | 前五找齐题数 |",
              "|---|---:|---:|---:|---:|"]
    for name in ("报关", "技术规范", "全部"):
        group = [q for q in ordinary if q["domain"] == name or name == "全部"]
        found = sum(complete(q["evidence_ranks"]) for q in group)
        same = sum(q["baseline_top5"] == q["merged"] for q in group)
        old, new = [fmean(sum(r is not None and r <= 5 for r in get(q))/len(q["evidence"]) for q in group)
                    for get in (lambda q: q["baseline"][-1], lambda q: q["evidence_ranks"])]
        table.append(f"| {name} | {len(group)} | {same}/{len(group)} | {old:.1%} → {new:.1%} | {found}/{len(group)} |")
    single_note = ("单文档题通过原路候选重新调用同一重排模型，逐题核对前五候选编号。"
                   if single_replay else "单文档题复用原检索结果，逐题核对路由与前五候选编号。")
    if single_replay:
        full_matches = sum(q["full_ranking_match"] for q in ordinary)
        single_note += f"完整候选排名一致 {full_matches}/{len(ordinary)} 题。"
    table += ["", single_note + "本轮使用四份资料的文档别名表，验证显式提到两个来源的拆问和合并策略。", "",
              "[原三组检索评测](professional-retrieval-comparison.md)。逐题原始名次、分路候选和最终合并结果保存在 "
              ".local-runtime/chunk-quality/professional/cross-document-retrieval/。", ""]
    args.report.write_text("\n".join(table), encoding="utf-8")
    print("Cross-document complete @5", [sum(complete(q["baseline"][i]) for q in cross) for i in range(3)],
          "->", sum(complete(q["evidence_ranks"]) for q in cross), "of", len(cross))
    print("Matched-budget complete @5:", sum(complete(q["matched_budget_ranks"]) for q in cross))
    print("Single-document identical top five:", sum(q["merged"] == q["baseline_top5"] for q in ordinary), "of", len(ordinary))


def main():
    cli = argparse.ArgumentParser(description=__doc__)
    cli.add_argument("phase", choices=("prepare", "report"))
    cli.add_argument("--out", type=Path, required=True)
    cli.add_argument("--prior", type=Path, required=True)
    cli.add_argument("--report", type=Path)
    cli.add_argument("--single-replay", type=Path)
    cli.add_argument("--embedding-url", default="http://127.0.0.1:11435/v1")
    args = cli.parse_args()
    if args.phase == "report" and args.report is None:
        cli.error("report requires --report")
    args.out.mkdir(parents=True, exist_ok=True)
    {"prepare": prepare, "report": results}[args.phase](args)


if __name__ == "__main__":
    main()
