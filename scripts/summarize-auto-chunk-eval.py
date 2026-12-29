"""Compare the same parsed documents and labels by format and content type."""
import argparse
from collections import Counter
import json
from pathlib import Path
from statistics import fmean

GROUPS = {
    "原生法规 PDF": ("privacy", "procurement"),
    "司法规则与行政法规 HTML": ("online_trial", "network_data"),
    "司法案例 HTML": ("property_cases",),
    "执法表格 XLSX": ("market_table",),
    "法院文书模板 DOCX": ("docx",),
    "司法局课件 PPTX": ("slides",),
    "跨文档证据": ("cross_source",),
}


def main():
    cli = argparse.ArgumentParser(description=__doc__)
    cli.add_argument("--results", type=Path, required=True)
    cli.add_argument("--gold", type=Path, required=True)
    args = cli.parse_args()
    report = json.loads((args.results / "recall.json").read_text(encoding="utf-8"))
    gold = [json.loads(line) for line in args.gold.read_text(encoding="utf-8").splitlines()]
    strategies = report["strategies"]
    by_id = {s: {q["id"]: q["evidence_ranks"] for q in v["queries"]} for s, v in strategies.items()}
    lines = ["# 按类型比较", "",
             "| 解析稿类型 | 题数 | 块数 旧版 → auto | 完整证据 旧版 → auto | Recall@1 | Recall@5 | Recall@10 |",
             "|---|---:|---:|---:|---:|---:|--:|"]
    for label, docs in GROUPS.items():
        ids = [g["id"] for g in gold if g["group"] in docs]
        cells = []
        for s, strategy in strategies.items():
            quality = strategy["quality"]
            blocks = sum(quality["documents"].get(d, {}).get("chunk_count", 0) for d in docs)
            evidence = [e for e in quality["evidence"] if e["doc"] in docs]
            ranks = [by_id[s][q] for q in ids]
            recall = [f"{fmean(sum(r is not None and r <= k for r in row) / len(row) for row in ranks):.1%}"
                      for k in (1, 5, 10)]
            cells.append([str(blocks) if blocks else "—",
                          f'{sum(e["whole_chunk"] for e in evidence)}/{len(evidence)}' if evidence else "—", *recall])
        pairs = [" → ".join(pair) for pair in zip(*cells)]
        lines.append(f'| {label} | {len(ids)} | ' + " | ".join(pairs) + " |")
    lines += ["", "跨文档题使用同一个索引，因此块数和完整证据已计入文档类别。", ""]
    for s, rows in by_id.items():
        ranks = [rows[g["id"]] for g in gold if g["group"] == "cross_source"]
        lines.append(f'- {s} 前五块找齐跨文档证据 {sum(all(r is not None and r <= 5 for r in row) for row in ranks)}/{len(ranks)}。')
    routes, rejected = Counter(), Counter()
    for doc in strategies["auto"]["auto_routes"].values():
        routes.update(doc["routes"])
        rejected.update(doc["rejections"])
    lines += ["", f"- auto 块级路由 {dict(routes)}。", f"- auto 块级降级记录 {dict(rejected)}。", ""]
    output = "\n".join(lines)
    (args.results / "by-type.md").write_text(output, encoding="utf-8")
    print(output)


if __name__ == "__main__":
    main()
