"""Rerank frozen candidates using explicit structure, relations, and pool provenance."""
import argparse
import hashlib
import importlib
import re
from pathlib import Path

shared = importlib.import_module("evaluate-professional-retrieval")
JSON_PATH = re.compile(r"^JSON path: (/[^\n]*)")
SCHEMA = re.compile(r"openapi|asyncapi|json\s*schema|模式|schema", re.I)
PRIORITY = re.compile(r"优先|先于|takes? precedence|precede|which.*priority|overrides?", re.I)
PRIORITY_TEXT = re.compile(r"takes? precedence over|has priority over|overrides?|supersedes?", re.I)
DEADLINE = re.compile(r"activeDeadlineSeconds|progressDeadlineSeconds|deadline|运行期限|时限|time limit", re.I)
RETRY = re.compile(r"backoffLimit|retry limit|retries|重试", re.I)
NEGATION = re.compile(r"\b(?:not|never|no|neither|without|unless|except)\b|n['’]t|并非|除非|不优先", re.I)
QUESTION = re.compile(r"谁|哪|是否|\b(?:which|what|whether|does)\b", re.I)
ROOT_ID = re.compile(r'(?m)^  "\$?id"\s*:\s*"([^"]+)"')
FAMILY = re.compile(r"\b(?:openapi|asyncapi|json\s*schema)\b", re.I)
SCHEMA_HOSTS = {
    "openapi": ("https://spec.openapis.org/oas/",),
    "asyncapi": ("http://asyncapi.com/definitions/", "https://asyncapi.com/definitions/"),
    "jsonschema": ("https://json-schema.org/", "http://json-schema.org/"),
}


def fields(query, translated):
    combined = query + " " + translated
    if not SCHEMA.search(combined):
        return None
    root = re.search(r"根(?:对象|级|属性|字段)|\broot\b|\btop[- ]level\b", combined, re.I)
    if re.search(r"草案|方言|\bdraft\b|\bdialect\b", combined, re.I):
        return ("exact", "/$schema", "")
    required = re.search(r"必填|必须包含|\brequired\b|\bmust (?:include|contain)\b", combined, re.I)
    named = re.search(r"\b(?:Response|RequestBody|Parameter|Header|Operation|Server|Channel)\b", query)
    if required and root:
        return ("exact", "/required", "")
    if required and named:
        return ("definition", named[0], "required")
    identifier = re.search(r"根(?:对象的?)?(?:级)?(?:属性|字段)\s*[\x60\x22\x27]?([A-Za-z][\w-]*)", query)
    if not identifier:
        identifier = re.search(r"\broot\s+(?:property|field)\s+[\x60\x22\x27]?([A-Za-z][\w-]*)", translated, re.I)
    if identifier:
        attribute = "format" if re.search(r"格式|\bformat\b", combined, re.I) else ""
        return ("prefix", "/properties/" + identifier[1], attribute)
    collection = re.search(r"\b([A-Za-z]+)\s+variables?\s+map\b", translated, re.I)
    if collection and re.search(r"\bvalue\b|值", combined, re.I):
        return ("map", collection[1], "variables")
    return None


def schema_owners(chunks):
    owners = {}
    for chunk in chunks:
        path = JSON_PATH.match(chunk["embedding_text"])
        if path and path[1] in ("/id", "/$id", "/"):
            root_id = ROOT_ID.search(chunk["text"])
            if root_id:
                owners[chunk["doc"]] = root_id[1]
    return owners


def allowed_schema(q, ranking, chunks, owners):
    query = q["query"]
    matches = [re.sub(r"\s+", "", v.casefold()) for v in FAMILY.findall(query)]
    family = next((v for v in matches if v != "jsonschema"), matches[0] if matches else "")
    version = re.search(r"\b(?:OpenAPI|AsyncAPI)\s+v?(\d+\.\d+(?:\.\d+)?)\b", query, re.I)
    docs = {chunks[i]["doc"] for i in ranking if JSON_PATH.match(chunks[i]["embedding_text"])}
    if family:
        docs = {doc for doc in docs if owners.get(doc, "").startswith(SCHEMA_HOSTS[family])}
    if version:
        docs = {doc for doc in docs if version[1] in owners.get(doc, "").split("/")}
    return next(iter(docs)) if len(docs) == 1 else None


def pointer_parts(path):
    return tuple(p.replace("~1", "/").replace("~0", "~") for p in path.split("/")[1:])


def has_field(body, name, depth, value_pattern=""):
    return bool(re.search(rf'(?m)^{"  " * depth}"{re.escape(name)}"\s*:\s*{value_pattern}', body))


def path_matches(q, chunk):
    match = JSON_PATH.match(chunk["embedding_text"])
    if not match:
        return False
    intent = fields(q["query"], q.get("query_en", ""))
    if intent is None:
        return False
    kind, target, attribute = intent
    parts = pointer_parts(match[1])
    body = chunk["text"]
    if kind == "exact":
        key = pointer_parts(target)[0]
        return parts in ((key,), ("",)) and has_field(body, key, 1, r"\[" if key == "required" else r'"')
    if kind == "prefix":
        parent = pointer_parts(target)
        return parts[:len(parent)] == parent and (
            not attribute or has_field(body, attribute, len(parent) + 1))
    if len(parts) < 2 or parts[0] not in ("definitions", "$defs"):
        return False
    if kind == "definition":
        return parts[1] == target and has_field(body, "required", 3, r"\[")
    return parts[1].casefold() == target.casefold() and has_field(body, "variables", 4) and has_field(body, "additionalProperties", 5)


def direction(left, right):
    if DEADLINE.search(left) and not RETRY.search(left) and RETRY.search(right) and not DEADLINE.search(right):
        return "deadline-first"
    if RETRY.search(left) and not DEADLINE.search(left) and DEADLINE.search(right) and not RETRY.search(right):
        return "retry-first"
    return None


def relation_directions(q, chunk):
    combined = q["query"] + " " + q.get("query_en", "")
    if not (PRIORITY.search(combined) and DEADLINE.search(combined) and RETRY.search(combined)):
        return set()
    if NEGATION.search(q["query"]) or (
        re.search(r"\bJob\b", q["query"], re.I) and not re.search(r"\bJobs?\b", chunk["embedding_text"], re.I)
    ):
        return set()
    statement = PRIORITY.search(q["query"])
    expected = None
    if statement and not QUESTION.search(q["query"]):
        expected = direction(q["query"][:statement.start()], q["query"][statement.end():])
    observed = set()
    for sentence in re.split(r"(?<=[.;!?。；！？])\s+|\n\s*\n", chunk["text"].replace(chr(96), "")):
        if NEGATION.search(sentence):
            continue
        for match in PRIORITY_TEXT.finditer(sentence):
            order = direction(sentence[:match.start()], sentence[match.end():])
            if order and (not expected or order == expected):
                observed.add(order)
    return observed


def reorder(q, chunks, signals, owners=None):
    ranking = q["rerank"]
    priority = []
    if "path" in signals and fields(q["query"], q.get("query_en", "")):
        doc = allowed_schema(q, ranking, chunks, owners if owners is not None else schema_owners(chunks))
        if doc is not None:
            priority.extend(i for i in ranking if chunks[i]["doc"] == doc and path_matches(q, chunks[i]))
    if "relation" in signals:
        directed = {i: relation_directions(q, chunks[i]) for i in ranking}
        if len(set().union(*directed.values())) == 1:
            priority.extend(i for i in ranking if directed[i])
    return list(dict.fromkeys([*priority[:5], *ranking]))


def main():
    cli = argparse.ArgumentParser(description=__doc__)
    cli.add_argument("--run", type=Path, required=True)
    cli.add_argument("--out", type=Path, required=True)
    cli.add_argument("--signals", nargs="+", required=True, choices=("path", "relation"))
    args = cli.parse_args()
    chunks_path = args.run / "chunks.json"
    candidates_path = args.run / "candidates.json"
    results = shared.read_json(args.run / "results.json")
    for path, key in ((chunks_path, "snapshot_hash"), (candidates_path, "candidate_hash")):
        if hashlib.sha256(path.read_bytes()).hexdigest() != results[key]:
            raise ValueError(f"Input does not match the frozen scores: {path}")
    chunks = shared.read_json(chunks_path)["chunks"]
    owners = schema_owners(chunks)
    results["evidence_signals"] = args.signals
    for q in results["questions"]:
        if sorted(q["rerank"]) != sorted(q["rrf"]):
            raise ValueError(f"Results do not contain the frozen pool: {q['id']}")
        ranking = reorder(q, chunks, args.signals, owners)
        q["previous_rerank"] = q["rerank"]
        q["rerank"] = ranking
    args.out.parent.mkdir(parents=True, exist_ok=True)
    shared.save_json(args.out, results)


if __name__ == "__main__":
    main()
