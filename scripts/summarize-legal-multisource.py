"""Summarize evidence retrieval by source and verify the frozen benchmark inputs."""
import argparse
import hashlib
import json
from pathlib import Path
import statistics


LABELS = {
    "legacy": "WeKnora 旧版",
    "structure": "结构保护",
    "structure-sat": "结构保护 + SaT",
    "llamaindex-raw": "LlamaIndex 原生",
    "llamaindex-capped": "LlamaIndex 限长",
    "llamaindex-legal": "LlamaIndex 限长 + 表格保护",
}


def digest(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def regroup(row_ids, rows, k):
    evidence = [rows[q] for q in row_ids]
    recall = statistics.fmean(sum(r is not None and r <= k for r in ranks) / len(ranks) for ranks in evidence)
    whole = sum(all(r is not None and r <= k for r in ranks) for ranks in evidence)
    return recall, whole


def main():
    cli = argparse.ArgumentParser(description=__doc__)
    cli.add_argument("--dataset", type=Path, required=True)
    cli.add_argument("--results", type=Path, required=True)
    args = cli.parse_args()
    data = json.loads((args.results / "recall.json").read_text())
    provenance = json.loads((args.dataset / "corpus-provenance.json").read_text())
    gold_path = args.dataset / "gold.jsonl"
    gold = [json.loads(line) for line in gold_path.read_text().splitlines() if line.strip()]
    if digest(gold_path) != data["gold_sha256"]:
        raise ValueError("Result and labels use different snapshots")
    groups = {row["id"]: [] for row in provenance}
    groups["cross_source"] = []
    for sample in provenance:
        doc = sample["id"]
        parsed = args.dataset / "corpus" / (doc + ".md")
        if digest(parsed) != sample["parsed_sha256"] or digest(parsed) != data["corpus_sha256"][doc]:
            raise ValueError(f"Snapshot differs for {doc}")
    for q in gold:
        groups[q["group"]].append(q["id"])
    strategies = data["strategies"]
    lines = ["# 多来源法律文档切片与召回对照", "",
             f'共 {len(provenance)} 份DocReader 解析稿、{len(set(p["issuer"] for p in provenance))} 个发布来源、'
             f'{len(gold)} 道题、{sum(len(q["evidence"]) for q in gold)} 段证据。'
             "先验证证据在解析稿中，再统一切片和用同一个本地 E5 模型纯向量召回。", "",
             "## 固定输入", "",
             "| 文档 | 发布方 | DocReader 输入 | 解析稿字符 |",
             "|---|---|---|---:|"]
    names = {"cross_source": "跨文档组合"}
    for doc in provenance:
        names[doc["id"]] = doc["name"]
        fmt = doc["docreader_input"].upper()
        if "original_format" in doc:
            fmt = "XLSX（官网 HTML 表转存）"
        elif "pages" in doc:
            fmt += f'（{doc["pages"]} 页）'
        lines.append(f'| [{doc["name"]}]({doc["url"]}) | {doc["issuer"]} | {fmt} | {doc["characters"]:,} |')
    lines += ["", "## 整体结果", "",
              "| 切片 | 块数 | 完整证据 | 完整表格记录 | 超 512 字符块 | Recall@1 | Recall@5 | Recall@10 | 全证据@5 |",
              "|---|---:|---:|---:|---:|---:|---:|---:|---:|"]
    for name, strategy in strategies.items():
        quality = strategy["quality"]
        docs = quality["documents"].values()
        rows = [row for doc in docs for row in doc["rows"]]
        stats = strategy["metrics"]
        lines.append(f'| {LABELS[name]} | {strategy["chunks"]} | '
                     f'{sum(e["whole_chunk"] for e in quality["evidence"])}/{len(quality["evidence"])} | '
                     f'{sum(r["whole_chunk"] for r in rows)}/{len(rows)} | '
                     f'{sum(doc["chunks_over_budget"] for doc in docs)} | '
                     f'{stats["recall@1"]:.1%} | {stats["recall@5"]:.1%} | {stats["recall@10"]:.1%} | '
                     f'{stats["all_evidence@5"]:.1%} |')
    lines += ["", "## 按来源的前五证据召回", "",
              "表中为 Recall@5。跨文档题另列，括号显示前五块同时找齐两份证据的题数。", "",
              "| 来源（题数） | " + " | ".join(LABELS[s] for s in strategies) + " |",
              "|---|" + "---:|" * len(strategies)]
    for src, ids in groups.items():
        cells = []
        for strategy in strategies.values():
            rows = {q["id"]: q["evidence_ranks"] for q in strategy["queries"]}
            recall, whole = regroup(ids, rows, 5)
            cells.append(f"{recall:.1%}" + (f"（{whole}/{len(ids)}）" if src == "cross_source" else ""))
        lines.append(f"| {names[src]}（{len(ids)}） | " + " | ".join(cells) + " |")
    lines += ["", "样本均未用于上一轮三份文档的策略选择。本轮参数保持上一轮配置。"
              "实验是对现有解析稿做召回对照，未测原件解析准确率、OCR、混合检索或生成答案。", ""]
    (args.results / "by-source.md").write_text("\n".join(lines), encoding="utf-8")
    print("\n".join(lines))


if __name__ == "__main__":
    main()
