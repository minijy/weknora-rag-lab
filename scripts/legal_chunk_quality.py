"""Source-grounded chunk diagnostics and experimental legal structure boundaries."""
from bisect import bisect_right
import re


ROW_START = re.compile(r"(?m)^A: \d+,\s*B:")
ROW_NOTES = re.compile(r"(?m)^A: (?:备注|说明)[：:]")
HEADING = re.compile(r"(?m)^(?:#{1,6}[ \t]+[^\n]+|附件[一二三四五六七八九十百]+[：:][^\n]+|第[一二三四五六七八九十百]+条[ \t]+[^\n]+)")
CLAUSE = re.compile(r"(?m)^\d+[.、][^\n]+")
FIELD_BREAK = re.compile(r",(?=[C-H]:)")
PUNCTUATION = re.compile(r"[。！？；]+|\n+")


def canonical(text):
    return re.sub(r"\s+", "", text)


def has_table_records(text):
    return ROW_START.search(text) is not None


def _records(text):
    starts = [match.start() for match in ROW_START.finditer(text)]
    records = []
    for start, end in zip(starts, starts[1:] + [len(text)]):
        note = ROW_NOTES.search(text, start, end)
        records.append((start, note.start() if note else end))
    return records


def _row_context(text, first_record):
    return " ".join(line.removeprefix("A: ").strip()
                    for line in text[:first_record].splitlines() if line.strip())[:160]


def _part(text, start, end, header=""):
    block = text[start:end]
    return {"start": start, "end": end, "text": block,
            "embedding_text": (header + "\n\n" if header else "") + block.strip()}


def _latest(ends, floor, ceiling):
    index = bisect_right(ends, ceiling) - 1
    return ends[index] if index >= 0 and ends[index] >= floor else None


def _split_range(text, start, end, size, overlap, tiers, header=""):
    low = start
    chunks = []
    while low < end:
        limit = min(low + size, end)
        if limit == end:
            stop = end
        else:
            minimum = low + size // 2
            stop = next((point for tier in tiers if (point := _latest(tier, minimum, limit)) is not None), limit)
        if text[low:stop].strip():
            chunks.append(_part(text, low, stop, header))
        if stop == end:
            break
        if overlap:
            # Align overlap to a known boundary. Start always advances even
            # if the previous break was forced in the middle of a long span.
            low = next((point for tier in tiers if (
                point := _latest(tier, max(low + 1, stop - overlap), stop - 1))
                is not None), max(low + 1, stop - overlap))
        else:
            low = stop
    return chunks


def structural_split(text, size, overlap, sentence_model=None):
    rows = _records(text)
    if rows:
        title = _row_context(text, rows[0][0])
        output = []
        sections = []
        cursor = 0
        for start, end in rows:
            if cursor < start:
                sections.append((cursor, start, False))
            sections.append((start, end, True))
            cursor = end
        if cursor < len(text):
            sections.append((cursor, len(text), False))
        for start, end, is_record in sections:
            # Keep each spreadsheet record together. When a record is too
            # large, prefer a field boundary and keep the title as context.
            fields = [m.start() + 1 for m in FIELD_BREAK.finditer(text, start, end)]
            punctuation = [m.end() for m in PUNCTUATION.finditer(text, start, end)]
            output.extend(_split_range(text, start, end, size, overlap,
                                       (fields, punctuation), title if is_record else ""))
        return output

    headings = list(HEADING.finditer(text))
    bounds = sorted({0, len(text), *(h.start() for h in headings)})
    heading_for = {h.start(): h.group() for h in headings}
    parent = ""
    output = []
    for start, end in zip(bounds, bounds[1:]):
        name = heading_for.get(start, "").strip().lstrip("#").strip()
        if name and name.startswith("附件"):
            parent = name
        context = " / ".join(dict.fromkeys(h for h in (parent, name) if h))[:160]
        clauses = [match.start() for match in CLAUSE.finditer(text, start, end)]
        paragraphs = [m.end() for m in re.finditer(r"\n{2,}", text[start:end])]
        paragraphs = [p + start for p in paragraphs]
        if sentence_model is not None:
            raw = text[start:end]
            segments = list(sentence_model.split(raw))
            if "".join(segments) != raw:
                raise ValueError("Sentence model altered source text")
            pos = start
            natural = []
            for segment in segments:
                pos += len(segment)
                natural.append(pos)
        else:
            natural = [m.end() for m in PUNCTUATION.finditer(text, start, end)]

        output.extend(_split_range(text, start, end, size, overlap,
                                   (clauses, paragraphs, natural), context))
    return output


def _coverage(text, chunks):
    diff = [0] * (len(text) + 1)
    bad_offsets = 0
    for chunk in chunks:
        start, end = chunk["start"], chunk["end"]
        if not (0 <= start < end <= len(text)) or text[start:end] != chunk["text"]:
            bad_offsets += 1
            continue
        diff[start] += 1
        diff[end] -= 1
    copies = uncovered = active = 0
    for index, char in enumerate(text):
        active += diff[index]
        if not char.isspace():
            uncovered += active == 0
            copies += max(0, active - 1)
    return bad_offsets, uncovered, copies


def _span_findings(text, spans, chunks, size):
    findings = []
    for start, end in spans:
        while end > start and text[end - 1].isspace():
            end -= 1
        if start >= end:
            continue
        findings.append({
            "start": start, "end": end,
            "fits_budget": end - start <= size,
            "whole_chunk": any(c["start"] <= start and c["end"] >= end for c in chunks),
            "excerpt": text[start:end][:95].replace("\n", " "),
        })
    return findings


def audit(corpus, gold, chunks, size):
    """Measure integrity against the existing parse output, before ranking."""
    by_doc = {doc: [c for c in chunks if c["doc"] == doc] for doc in corpus}
    evidence = [
        {"id": example["id"], "doc": item["doc"], "quote": item["quote"],
         "whole_chunk": any(canonical(item["quote"]) in c["canonical_text"] for c in by_doc[item["doc"]])}
        for example in gold for item in example["evidence"]
    ]
    docs = {}
    for doc, text in corpus.items():
        parts = by_doc[doc]
        mismatch, missing, overlap = _coverage(text, parts)
        docs[doc] = {
            "chunk_count": len(parts),
            "nonspace_source_chars": len(canonical(text)),
            "uncovered_nonspace_chars": missing,
            "duplicated_nonspace_chars": overlap,
            "offset_mismatches": mismatch,
            "chunks_over_budget": sum(len(part["text"]) > size for part in parts),
            "longest_chunk_chars": max((len(part["text"]) for part in parts), default=0),
            "short_chunks": sum(len(canonical(part["text"])) < 80 for part in parts),
            "rows": _span_findings(text, _records(text), parts, size),
            "clauses": _span_findings(text, [m.span() for m in CLAUSE.finditer(text)], parts, size),
        }
    return {"evidence": evidence, "documents": docs}


def quality_markdown(strategies):
    lines = ["# 切片质量检查", "", "源偏移以固定解析稿为准。完整证据是指至少一个分块包含整段标注文本。",
             "表格只统计解析稿里可以用 A/B 列标记定位的工作表记录。未能定位真实表格行的 PDF 不计入这一列。",
             "条款统计独立编号的文本行。短块定义为少于 80 个非空白字符，标题和短表项也可能被计入。", "",
             "| 策略 | 块数 | 完整证据 | 完整表格记录 | 完整编号行 | 漏失非空白字符 | 重叠非空白字符 | 短块 | 超预算块 | 最大块字符数 | 偏移不一致 |",
             "|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|"]
    notes = []
    for strategy, result in strategies.items():
        quality = result["quality"]
        docs = list(quality["documents"].values())
        evidence = quality["evidence"]
        rows = [record for doc in docs for record in doc["rows"]]
        clauses = [clause for doc in docs for clause in doc["clauses"]]

        def retained(items):
            return f'{sum(i["whole_chunk"] for i in items)}/{len(items)}' if items else "—"

        lines.append(f'| {strategy} | {result["chunks"]} | {retained(evidence)} | {retained(rows)} | {retained(clauses)} | '
                     f'{sum(d["uncovered_nonspace_chars"] for d in docs)} | {sum(d["duplicated_nonspace_chars"] for d in docs)} | '
                     f'{sum(d["short_chunks"] for d in docs)} | {sum(d["chunks_over_budget"] for d in docs)} | '
                     f'{max(d.get("longest_chunk_chars", 0) for d in docs) or "—"} | '
                     f'{sum(d["offset_mismatches"] for d in docs)} |')
        for item in evidence:
            if not item["whole_chunk"]:
                notes.append(f'- {strategy} / {item["id"]} / {item["doc"]} 缺少完整单块证据：{item["quote"]}')
    if notes:
        lines.extend(["", "## 被切断的证据", "", *notes])
    return "\n".join(lines) + "\n"
