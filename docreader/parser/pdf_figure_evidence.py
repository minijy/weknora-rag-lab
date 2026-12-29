"""Recognize evidence that can be tied to printed PDF figure labels."""

import re

_RANK_CAPTION = re.compile(r"\b(?:streamflow|runoff)\s+ranks?\b", re.I)
_CALLOUT = re.compile(r"\b([A-Z]{2})\s*\(\s*(\d{1,3})\s*\)")
_PACKAGE_ALIAS = re.compile(r"\bT0-(\d{2,3})\b")
_PACKAGE_NAME = re.compile(r"\bTO-(\d{2,3})\b")


def printed_figure_evidence(caption: str, lines: list[str]) -> dict:
    if _RANK_CAPTION.search(caption) and any(line.strip().lower() == "rank" for line in lines):
        callouts = {}
        ambiguous = set()
        for line in lines:
            for label, rank in _CALLOUT.findall(line):
                if label in callouts and callouts[label] != rank:
                    ambiguous.add(label)
                callouts[label] = rank
        return {
            "kind": "rank_map",
            "printed_callouts": {label: rank for label, rank in callouts.items() if label not in ambiguous},
            "review_reason": "map_spatial_rank_unverified",
        }
    aliases = sorted({match[0] for line in lines for match in _PACKAGE_ALIAS.finditer(line)})
    if aliases:
        return {"kind": "package_labels", "printed_aliases": aliases}
    return {}


def corroborate_package_labels(evidence: dict, document_text: str) -> None:
    """Resolve an ambiguous chart glyph only with the same document's spelling."""
    names = set(_PACKAGE_NAME.findall(document_text))
    for item in evidence.values():
        if item["kind"] != "package_labels":
            continue
        aliases = item.pop("printed_aliases")
        item["canonical_labels"] = {label: "TO-" + label[3:] for label in aliases if label[3:] in names}
        if len(item["canonical_labels"]) != len(aliases):
            item["review_reason"] = "package_label_unverified"
