"""Verify a frozen cross-domain run and report quality and recall by domain."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import re
from statistics import fmean
import subprocess


TABLE_RULE = re.compile(r"^\s*\|(?:\s*:?-{3,}:?\s*\|){2,}\s*$")


def digest(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def markdown_data_rows(text):
    inside, offset = False, 0
    for line in text.splitlines(keepends=True):
        stripped = line.strip()
        if TABLE_RULE.fullmatch(line):
            inside = True
        elif inside and stripped.startswith("|") and stripped.endswith("|"):
            yield offset, offset + len(line.rstrip())
        else:
            inside = False
        offset += len(line)


def recall(rows, k):
    return fmean(sum(rank is not None and rank <= k for rank in row) / len(row) for row in rows)


def main():
    cli = argparse.ArgumentParser(description=__doc__)
    cli.add_argument("--frozen", type=Path, required=True)
    cli.add_argument("--results", type=Path, required=True)
    cli.add_argument("--chunker", type=Path, required=True)
    args = cli.parse_args()
    data = json.loads((args.results / "recall.json").read_text(encoding="utf-8"))
    gold_path = args.frozen / "gold.jsonl"
    if digest(gold_path) != data["gold_sha256"]:
        raise ValueError("Mismatched gold labels")
    gold = [json.loads(line) for line in gold_path.read_text(encoding="utf-8").splitlines()]
    sources = json.loads((args.frozen / "corpus-provenance.json").read_text(encoding="utf-8"))
    domain_docs = {}
    tables, over_budget = {}, {}
    for source in sources:
        doc = source["id"]
        domain_docs.setdefault(source["domain"], []).append(doc)
        path = args.frozen / "corpus" / f"{doc}.md"
        if digest(path) != source["parsed_sha256"] or digest(path) != data["corpus_sha256"][doc]:
            raise ValueError(f"Mismatched parsed text at {doc}")
        body = path.read_text(encoding="utf-8")
        records = list(markdown_data_rows(body))
        for strategy in data["strategies"]:
            command = [str(args.chunker.resolve()), "-strategy", strategy, "-size", str(data["size"]),
                       "-overlap", str(data["overlap"])]
            run = json.loads(subprocess.run(command, input=body, text=True, check=True, capture_output=True,
                                           env=os.environ).stdout)
            chunks = run["chunks"]
            summary = data["strategies"][strategy]["quality"]["documents"][doc]
            if len(chunks) != summary["chunk_count"]:
                raise ValueError(f"Splitter rerun disagrees for {doc}/{strategy}")
            tables[doc, strategy] = len(records), sum(any(
                c["start"] <= start and c["end"] >= end for c in chunks
            ) for start, end in records)
            over_budget[doc, strategy] = sum(len(c["embedding_text"]) > data["size"] for c in chunks)
    lines = ["## 类型和文档", "",
             "| 分组 | 题数 | 块数 旧版 → auto | 完整证据 | Recall@1 | Recall@5 | Recall@10 | 多证据题前五找齐 |",
             "|---|---:|---:|---:|---:|---:|---:|---:|"]
    groups = [("全部", [s["id"] for s in sources], False)]
    for domain, docs in domain_docs.items():
        groups.extend([(domain, docs, False), *[(doc, [doc], True) for doc in docs]])
    for title, docs, only_single in groups:
        questions = [q for q in gold if all(e["doc"] in docs for e in q["evidence"])
                     and (not only_single or len(q["evidence"]) == 1)]
        ids = {q["id"] for q in questions}
        columns = []
        for strategy in data["strategies"].values():
            quality = strategy["quality"]
            count = sum(quality["documents"][doc]["chunk_count"] for doc in docs)
            evidence = [e for e in quality["evidence"] if e["id"] in ids]
            rows = [q["evidence_ranks"] for q in strategy["queries"] if q["id"] in ids]
            multi = [row for row in rows if len(row) > 1]
            all5 = sum(all(rank is not None and rank <= 5 for rank in row) for row in multi)
            columns.append([str(count), f'{sum(e["whole_chunk"] for e in evidence)}/{len(evidence)}',
                            *[f"{recall(rows, k):.1%}" for k in (1, 5, 10)],
                            f"{all5}/{len(multi)}" if multi else "—"])
        lines.append(f"| {title} | {len(ids)} | " + " | ".join(" → ".join(pair) for pair in zip(*columns)) + " |")
    lines.extend(["", "所有指标按旧版 → auto 排列。逐文档行仅统计单文档题。",
                  "", "## Markdown 表格行质量", "",
                  "| 文档 | 表内数据行 | 单块中完整保留的行 旧版 → auto |",
                  "|---|---:|---:|"])
    for doc, _ in tables:
        if _ == "legacy":
            total, legacy = tables[doc, "legacy"]
            _, auto = tables[doc, "auto"]
            if total:
                lines.append(f"| {doc} | {total} | {legacy} → {auto} |")
    lines += ["", "超预算按实际送给 Embedding 的字符数统计，含附加标题上下文。",
              f'- 旧版超预算 {sum(over_budget[d, "legacy"] for d in data["corpus_sha256"])} 块。',
              f'- auto 超预算 {sum(over_budget[d, "auto"] for d in data["corpus_sha256"])} 块。', ""]
    result = "\n".join(lines)
    (args.results / "by-domain.md").write_text(result, encoding="utf-8")
    print(result)


if __name__ == "__main__":
    main()
