"""Test question decomposition and source discovery on the fixed four-document corpus."""
import argparse
from collections import Counter
import importlib
import json
from pathlib import Path
import re
import shutil

from legal_chunk_quality import canonical

replay = importlib.import_module("evaluate-professional-retrieval")
scoped = importlib.import_module("evaluate-cross-document-retrieval")
summary = importlib.import_module("summarize-professional-retrieval")

ZH_INTENT = re.compile(r"吗|要不要|能不能|是否|多久|几次|哪个|哪里|谁|怎么|怎么办|如何|何时|什么")
EN_INTENT = re.compile(r"\b(?:what|which|when|where|who|how|can|could|should|does|do|is|are|must)\b", re.I)
EN_CONDITION = re.compile(r"^(?:if|when|while|unless|provided)\b", re.I)
EN_DIRECT_WHEN = re.compile(r"^when\s+(?:is|are|can|could|should|does|do|must|will)\b", re.I)
COMPOUND = re.compile(r"[?？；;]|,?\s+and\s+|[，,]|以及|并且|同时|另外", re.I)


def split_question(query):
    """Select an explicit boundary between two interrogative clauses."""
    for match in COMPOUND.finditer(query):
        left = query[:match.start()].strip(" ,，;；?？")
        right = query[match.end():].strip(" ,，;；?？")
        if len(left) < 6 or len(right) < 6:
            continue
        is_chinese = bool(re.search(r"[\u4e00-\u9fff]", query))
        intent = ZH_INTENT if is_chinese else EN_INTENT
        left_intent = left
        if not is_chinese and EN_CONDITION.search(left) and not EN_DIRECT_WHEN.search(left):
            # An introductory condition is part of the question that
            # follows it. A comma inside the left clause may end it.
            _, _, left_intent = left.partition(",")
        if intent.search(left_intent) and intent.search(right):
            return [left, right]
    return []


def prepare(args):
    import numpy as np

    prior = replay.read_json(args.prior / "results.json")
    source = args.prior / "chunks.json"
    if replay.sha(source.read_bytes()) != prior["snapshot_hash"]:
        raise ValueError("Chunk snapshot differs from the previous benchmark")
    shutil.copyfile(source, args.out / "chunks.json")
    chunks = replay.read_json(source)["chunks"]
    labels = [json.loads(line) for line in args.gold.read_text().splitlines()]
    old = {q["id"]: q for q in prior["questions"]}
    requests = []
    manifest = []
    for q in labels:
        parts = split_question(q["query"])
        alias_split = scoped.plan(q["query"])
        manifest.append({"id": q["id"], "split": parts, "alias_split": alias_split})
        requests.append({"id": q["id"] + "/whole", "query": q["query"], "pool": prior["depth"]})
        for i, query in enumerate(parts, 1):
            requests.append({"id": f"{q['id']}/{i}", "query": query, "pool": prior["depth"] // len(parts)})
        if alias_split:
            raise ValueError(f"Question still explicitly names two known sources: {q['id']}")
        if q.get("origin") and q["evidence"] != old[q["origin"]]["evidence"]:
            raise ValueError(f"Original evidence changed for {q['id']}")
        if len({e["doc"] for e in q["evidence"]}) != 2:
            raise ValueError(f"Expected two different source documents on {q['id']}")

    embed = importlib.import_module("evaluate-legal-chunks").Embedder(args.embedding_url, prior["embedding_model"])
    passages = embed.encode([c["embedding_text"] for c in chunks], "passage")
    vectors = embed.encode([q["query"] for q in requests], "query")
    for q, v, keywords in zip(requests, vectors, replay.keywords(chunks, requests, prior["depth"]), strict=True):
        ranked = np.argsort(-(passages @ v), kind="stable").tolist()
        vector = ranked[:prior["depth"]]
        fusion = replay.fuse(vector, keywords)
        q.update(vector=vector, keyword=keywords, rrf_full=fusion, rrf=fusion[:q["pool"]])
    replay.save_json(args.out / "candidates.json", {
        "snapshot_hash": prior["snapshot_hash"], "depth": prior["depth"],
        "embedding_model": prior["embedding_model"], "questions": requests,
    })
    replay.save_json(args.out / "plans.json", manifest)
    print(f"Prepared {len(labels)} whole queries and {len(requests) - len(labels)} automatic subqueries.", flush=True)


def route_documents(order, chunks, document_limit):
    """Give each leading candidate document a turn within the subquery."""
    by_doc = {}
    for hit in order:
        doc = chunks[hit]["doc"]
        if doc not in by_doc:
            if len(by_doc) == document_limit:
                continue
            by_doc[doc] = []
        by_doc[doc].append(hit)
    return list(by_doc), scoped.interleave(by_doc.values(), len(order))


def merge_evidence(whole, routes):
    if not routes:
        return whole[:5]
    return scoped.interleave(routes, 5)


def diagnose(expected_doc, route, gold, final_rank):
    if not route:
        return "未拆问"
    ranks = {stage: summary.ranks(route[stage], [gold])[0] for stage in ("vector", "keyword", "rrf", "rerank")}
    if final_rank is not None and final_rank <= 5:
        return "进前五"
    if ranks["rrf"] is None:
        return "融合截断" if ranks["vector"] is not None or ranks["keyword"] is not None else "候选缺失"
    if expected_doc not in route["selected_docs"]:
        return "文档路由错误"
    rank_inside = summary.ranks(route["scoped"], [gold])[0]
    if rank_inside is not None and rank_inside <= 5:
        return "合并席位截断"
    return "分路排序靠后"


def check_single_document(args, before):
    independent = replay.read_json(args.single_replay)
    for key in ("snapshot_hash", "depth", "embedding_model", "reranker_revision", "reranker_max_tokens"):
        if independent[key] != before[key]:
            raise ValueError(f"Single-document replay parameters changed: {key}")
    single = {q["id"]: q for q in independent["questions"]}
    checked = []
    for q in before["questions"]:
        if len({e["doc"] for e in q["evidence"]}) != 1:
            continue
        if split_question(q["query"]):
            raise ValueError(f"Single-document question entered the split route: {q['id']}")
        other = single[q["id"]]
        if other["query"] != q["query"] or any(other[s] != q[s] for s in ("vector", "keyword", "rrf", "rerank")):
            raise ValueError(f"Independent single-document replay changed: {q['id']}")
        merged = merge_evidence(other["rerank"], [])
        if merged != q["rerank"][:5]:
            raise ValueError(f"Single-document top five changed: {q['id']}")
        checked.append({"id": q["id"], "domain": q["domain"], "top5": merged,
                        "complete": scoped.complete(summary.ranks(merged, q["gold_chunks"]))})
    if {q["id"] for q in checked} != set(single):
        raise ValueError("Single-document coverage mismatch")
    return checked


def report(args):
    chunks = replay.read_json(args.out / "chunks.json")["chunks"]
    before = replay.read_json(args.prior / "results.json")
    run = replay.read_json(args.out / "results.json")
    if replay.sha((args.out / "chunks.json").read_bytes()) != run["snapshot_hash"]:
        raise ValueError("Reranked candidates refer to a different chunk snapshot")
    for key in ("snapshot_hash", "depth", "embedding_model", "reranker_revision", "reranker_max_tokens"):
        if run[key] != before[key]:
            raise ValueError(f"Model or snapshot changed: {key}")
    labels = [json.loads(line) for line in args.gold.read_text().splitlines()]
    plans = {x["id"]: x for x in replay.read_json(args.out / "plans.json")}
    ranked = {q["id"]: q for q in run["questions"]}
    texts = [canonical(c["text"]) for c in chunks]
    rows = []
    for q in labels:
        item = plans[q["id"]]
        gold = [[i for i, c in enumerate(chunks) if c["doc"] == e["doc"] and canonical(e["quote"]) in texts[i]]
                for e in q["evidence"]]
        if not all(gold):
            raise ValueError(f"Missing annotated evidence in frozen chunks: {q['id']}")
        whole = ranked[q["id"] + "/whole"]
        if q["query"] != whole["query"] or item["split"] != split_question(q["query"]):
            raise ValueError(f"Question changed after planning: {q['id']}")
        routes, old_routes = [], []
        for i, subquestion in enumerate(item["split"], 1):
            b = ranked[f"{q['id']}/{i}"]
            if subquestion != b["query"] or not b["rerank"]:
                raise ValueError(f"Missing rankings on {b['id']}")
            selected_docs, hits = route_documents(b["rerank"], chunks, args.documents_per_branch)
            routes.append({**b, "selected_docs": selected_docs, "scoped": hits})
            _, previous = route_documents(b["rerank"], chunks, 1)
            old_routes.append(previous)
        merged = merge_evidence(whole["rerank"], [b["scoped"] for b in routes])
        before_merge = merge_evidence(whole["rerank"], old_routes)
        whole_ranks = summary.ranks(whole["rerank"], gold)
        old_ranks = summary.ranks(before_merge, gold)
        open_ranks = summary.ranks(merged, gold)
        failure = [diagnose(e["doc"], routes[i] if routes else None, gold[i], open_ranks[i])
                   for i, e in enumerate(q["evidence"])]
        if not routes:
            failure = ["整问回退命中" if r is not None else "未拆问，整问回退未进前五" for r in open_ranks]
        branch_ranks = []
        for i, b in enumerate(routes):
            branch_ranks.append({s: summary.ranks(b[s], [gold[i]])[0]
                                 for s in ("vector", "keyword", "rrf", "rerank", "scoped")})
        rows.append({**q, "whole_ranks": whole_ranks, "old_ranks": old_ranks, "old_merged": before_merge,
                     "open_ranks": open_ranks, "merged": merged,
                     "routes": routes, "failure": failure, "branch_ranks": branch_ranks})

    single_checks = check_single_document(args, before)
    replay.save_json(args.out / "comparison.json", {
        "snapshot_hash": run["snapshot_hash"], "documents_per_branch": args.documents_per_branch,
        "questions": rows, "single": single_checks,
    })
    lines = [
        "# 开放式跨文档检索的多候选文档复测", "",
        f"使用上一轮的 4 份报关和技术规范资料与 {len(chunks)} 个固定切片。原 4 道题删除来源指示，再新增 6 道。"
        "对照沿用上一轮相同的子问、E5、SQLite BM25、RRF 和重排结果。"
        f"每个子问按各文档首次出现的重排名次选前 {args.documents_per_branch} 个不同文档，"
        "文档之间交替取块，各文档内部保留重排顺序，然后两路交替合并并去重。"
        "整问重排 50 块，拆问每路重排 25 块。识别不出两个独立疑问分句时按整问检索。", "",
        "测试的是离线规则原型。拆问与选文档只读取问题和检索结果，证据和来源标注只用于评分。"
        "原有别名路由在这些题上单独检查能否拆问。该批材料和题目规模适合检查失败环节。", "",
        "| 分组 | 题数 | 自动拆成两问 | 两路均保留正确来源 | 整问前五找齐 | 单文档锁定前五找齐 | 多文档路由前五找齐 |",
        "|---|---:|---:|---:|---:|---:|---:|",
    ]
    groups = [
        ("报关", [q for q in rows if q["domain"] == "报关"]),
        ("技术规范", [q for q in rows if q["domain"] == "技术规范"]),
        ("原题改写", [q for q in rows if q.get("origin")]),
        ("新增题", [q for q in rows if not q.get("origin")]),
        ("全部", rows),
    ]
    for name, subset in groups:
        correct = sum(bool(q["routes"]) and all(e["doc"] in b["selected_docs"]
                                                for e, b in zip(q["evidence"], q["routes"])) for q in subset)
        lines.append(f"| {name} | {len(subset)} | {sum(bool(q['routes']) for q in subset)} | {correct} | "
                     f"{sum(scoped.complete(q['whole_ranks']) for q in subset)} | "
                     f"{sum(scoped.complete(q['old_ranks']) for q in subset)} | "
                     f"{sum(scoped.complete(q['open_ranks']) for q in subset)} |")
    lines += ["", f"旧别名规则成功拆问 {sum(bool(p['alias_split']) for p in plans.values())}/{len(rows)} 道。", "",
              "## 逐题结果", "",
              "| 题号 | 问题 | 单文档锁定前五 | 多文档路由前五 | 修复后最先漏在哪一步 |",
              "|---|---|---:|---:|---|"]
    for q in rows:
        lines.append("| " + " | ".join((q["id"], summary.escape(q["query"]), scoped.fmt(q["old_ranks"]),
                                        scoped.fmt(q["open_ranks"]), " / ".join(q["failure"]))) + " |")
    lines += ["", "证据名次按标注顺序列出。— 表示该证据未进入前五。", "",
              "## 拆问、选文档和证据名次", "",
              "| 子问 | 问句 | 保留的候选文档 → 应找的文档 | 对应证据的向量 / 关键词 / 融合 / 重排 / 路由后子问排名 |",
              "|---|---|---|---:|"]
    for q in rows:
        for b, truth, ords in zip(q["routes"], q["evidence"], q["branch_ranks"]):
            lines.append("| " + " | ".join((b["id"], summary.escape(b["query"]),
                             f"{', '.join(b['selected_docs'])} → {truth['doc']}", scoped.fmt(list(ords.values())))) + " |")
    lines += ["", "文档编号中 customs_guide 为办事指南，customs_rules 为申报管理规定，robots_rfc 为爬虫规则规范，csv_rfc 为逗号分隔文本规范。", "",
              "## 单文档回归", "",
              "| 领域 | 题数 | 前五名单一致 | Recall@5 修复前 → 修复后 |", "|---|---:|---:|---:|"]
    for domain in ("报关", "技术规范", "全部"):
        subset = [q for q in single_checks if domain == "全部" or q["domain"] == domain]
        if subset:
            hits = sum(q["complete"] for q in subset)
            lines.append(f"| {domain} | {len(subset)} | {len(subset)}/{len(subset)} | "
                         f"{hits/len(subset):.1%} → {hits/len(subset):.1%} |")
    lines += ["", "单文档题调用无拆问的合并入口。通过相同切片、同一模型的独立重排记录核对完整候选名次，"
              "再比较合并前后的前五块。", "",
              "本轮重放保存的候选和模型排序，只改变文档保留与合并。"
              "[试题和标注](../../testdata/professional_chunk_eval/open-cross-document.jsonl) · "
              "[修复前逐题报告](professional-open-cross-document.md)。", ""]
    args.report.write_text("\n".join(lines), encoding="utf-8")
    print("Failures:", dict(Counter(stage for q in rows for stage in q["failure"])), flush=True)


def main():
    cli = argparse.ArgumentParser(description=__doc__)
    cli.add_argument("phase", choices=("prepare", "report"))
    cli.add_argument("--out", type=Path, required=True)
    cli.add_argument("--prior", type=Path, required=True)
    cli.add_argument("--gold", type=Path, required=True)
    cli.add_argument("--report", type=Path)
    cli.add_argument("--single-replay", type=Path)
    cli.add_argument("--documents-per-branch", type=int, default=2)
    cli.add_argument("--embedding-url", default="http://127.0.0.1:11435/v1")
    args = cli.parse_args()
    if args.phase == "report" and (args.report is None or args.single_replay is None or args.documents_per_branch < 1):
        cli.error("report requires --report, --single-replay and a positive document limit")
    args.out.mkdir(parents=True, exist_ok=True)
    {"prepare": prepare, "report": report}[args.phase](args)


if __name__ == "__main__":
    main()
