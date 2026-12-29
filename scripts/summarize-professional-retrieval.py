"""Compare evidence ranks and diagnose missing candidates or ordering losses."""
import argparse
from collections import Counter
import json
from pathlib import Path
from statistics import fmean

STAGES = ("vector", "keyword", "rrf", "rerank")
TRIALS = ("vector", "rrf", "rerank")


def ranks(order, gold_chunks):
    rank = {idx: i for i, idx in enumerate(order, 1)}
    return [min((rank[i] for i in accepted if i in rank), default=None) for accepted in gold_chunks]


def outcome(vrank, krank, frank, rrank):
    if frank is None:
        return "融合截断" if vrank is not None or krank is not None else "两路候选均缺"
    if rrank is None:
        raise ValueError("Rerank must preserve the candidate set")
    if rrank <= 5:
        if frank > 5:
            return "重排补进前五"
        if vrank is None or vrank > 5:
            return "融合补进前五"
        return "三组均在前五"
    if frank <= 5:
        return "重排挤出前五"
    return "入池但排在前五外"


def summary(name, qs):
    recalls = []
    for k in (1, 5, 10):
        metric = [f"{fmean(sum(r is not None and r <= k for r in q['ranks'][s])/len(q['evidence']) for q in qs):.1%}"
                  for s in TRIALS]
        recalls.append(" / ".join(metric))
    all_five = [str(sum(all(r is not None and r <= 5 for r in q["ranks"][s]) for q in qs)) for s in TRIALS]
    total = sum(len(q["evidence"]) for q in qs)
    vector = sum(sum(r is not None for r in q["ranks"]["vector"]) for q in qs)
    union = sum(q["union_found"] for q in qs)
    pool = sum(sum(r is not None for r in q["ranks"]["rrf"]) for q in qs)
    return "| " + " | ".join([name, str(len(qs)), *recalls, " / ".join(all_five),
                              " / ".join(f"{n}/{total}" for n in (vector, union, pool))]) + " |"


def escape(text):
    return text.replace("|", "\\|").replace("\n", " ")


def fmt(numbers):
    return " / ".join(str(n) if n is not None else "—" for n in numbers)


def main():
    cli = argparse.ArgumentParser(description=__doc__)
    cli.add_argument("--results", type=Path, required=True)
    cli.add_argument("--report", type=Path, required=True)
    args = cli.parse_args()
    data = json.loads(args.results.read_text(encoding="utf-8"))
    depth = data["depth"]
    qs = data["questions"]
    for q in qs:
        if sorted(q["rrf"]) != sorted(q["rerank"]):
            raise ValueError(f"Candidate set changed on {q['id']}")
        q["ranks"] = {s: ranks(q[s], q["gold_chunks"]) for s in STAGES}
        q["union_found"] = sum(v is not None or k is not None for v, k in zip(q["ranks"]["vector"], q["ranks"]["keyword"]))
        q["outcomes"] = [outcome(*row) for row in zip(*(q["ranks"][s] for s in STAGES))]
    lines = [
        "# 报关与技术规范检索逐题对照", "",
        f"使用上一轮的 4 份解析稿、{data['chunks']} 个切片、{len(qs)} 道题和 {sum(len(q['evidence']) for q in qs)} 段原标注证据。"
        "四份文档合库搜索，两领域各 14 题。",
        f"向量和关键词各取前 {depth}。关键词使用 SQLite FTS5 BM25 和 Lite 的汉字二元分词规则。"
        f"融合使用 WeKnora Lite 默认 RRF 权重 0.7 / 0.3 和 k=60。融合前 {depth} 块送给重排器。",
        "本轮走离线检索阶段对照。向量使用精确余弦排名，交叉编码器测试纯排序。"
        "同一份切片快照提供正文和原有标题上下文，沿用上一轮 Embedding 输入。",
        "", f"向量模型为 {data['embedding_model']}。重排模型为 {data['reranker']}，快照 {data['reranker_revision']}，"
        f"查询和块的输入合计上限 {data['reranker_max_tokens']} tokens。",
        f"固定切片文件 SHA-256 为 {data['snapshot_hash']}。", "",
        "## 按领域与题型", "",
        "| 分组 | 题数 | Recall@1 | Recall@5 | Recall@10 | 前五找齐全证据题数 | 向量候选 / 两路并集 / 重排入池证据数 |",
        "|---|---:|---:|---:|---:|---:|---:|",
        summary("全部", qs),
    ]
    for domain in dict.fromkeys(q["domain"] for q in qs):
        items = [q for q in qs if q["domain"] == domain]
        lines.append(summary(domain, items))
        for kind in dict.fromkeys(q["type"] for q in items):
            lines.append(summary(f"↳ {kind}", [q for q in items if q["type"] == kind]))
    lines += [
        "", "召回和全证据题数按纯向量 / 关键词加向量 / 混合加重排排列。"
        "Recall@K 按题平均前 K 块覆盖的证据比例。候选数按标注证据计数。", "",
        "## 逐题证据名次", "",
        "数字为证据第一次命中的名次，从 1 开始。双证据按证据栏顺序列出。— 表示该证据未进入此列候选。"
        "融合截断附带完整融合榜上的位置。诊断以最终前五为界。",
        "", "| 领域 | 题型 | 题号与问题 | 证据 | 向量 | 关键词 | 融合入池 | 重排 | 诊断 |",
        "|---|---|---|---|---:|---:|---:|---:|---|",
    ]
    for q in sorted(qs, key=lambda q: (q["domain"], q["type"], q["id"])):
        diagnoses = []
        for reason, rank in zip(q["outcomes"], ranks(q["rrf_full"], q["gold_chunks"])):
            diagnoses.append(f"{reason}（第 {rank}）" if reason == "融合截断" else reason)
        row = [q["domain"], q["type"], q["id"] + " " + escape(q["query"]),
               " / ".join(escape(e["quote"]) for e in q["evidence"]),
               *[fmt(q["ranks"][s]) for s in STAGES], " / ".join(diagnoses)]
        lines.append("| " + " | ".join(row) + " |")
    counts = Counter(tag for q in qs for tag in q["outcomes"])
    lines += ["", "## 按证据统计", ""] + [f"- {tag} {n} 段。" for tag, n in counts.most_common()]
    args.report.write_text("\n".join(lines) + "\n", encoding="utf-8")


if __name__ == "__main__":
    main()
