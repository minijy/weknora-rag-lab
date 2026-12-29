import importlib

import pytest

ranker = importlib.import_module("rerank-weknora-evidence")


def chunk(doc, path, text):
    return {"doc": doc, "text": text, "embedding_text": "JSON path: " + path + "\n" + text}


def test_root_field_requires_matching_document_version_and_scope():
    chunks = [
        chunk("other", "/required", '  "required": ["wrong"],'),
        chunk("right", "/properties/options/required", '    "required": ["nested"],'),
        chunk("right", "/required", '  "required": ["right"],'),
        chunk("other", "/$id", '  "$id": "https://spec.openapis.org/oas/3.0/schema/v1",'),
        chunk("right", "/$id", '  "$id": "https://spec.openapis.org/oas/3.1/schema/v1",'),
    ]
    q = {"query": "OpenAPI 3.1 根对象必须包含哪些键？", "rerank": [0, 1, 2]}
    assert ranker.reorder(q, chunks, ("path",)) == [2, 0, 1]
    q["query"] = "根对象的模式必须包含哪些键？"
    assert ranker.reorder(q, chunks, ("path",)) == [0, 1, 2]


def test_named_required_field_rejects_nested_and_case_different_fields():
    q = {"query": "OpenAPI 的 Response 必填键是什么？"}
    assert ranker.path_matches(q, chunk("api", "/definitions/Response/properties", '      "required": ["description"],'))
    assert not ranker.path_matches(q, chunk("api", "/definitions/Response/properties/Data", '          "required": ["id"],'))
    assert not ranker.path_matches(q, chunk("api", "/definitions/response", '      "required": ["id"],'))


@pytest.mark.parametrize("sentence,expected", [
    ("activeDeadlineSeconds takes precedence over backoffLimit.", {"deadline-first"}),
    ("backoffLimit takes precedence over activeDeadlineSeconds.", set()),
    ("activeDeadlineSeconds never takes precedence over backoffLimit.", set()),
    ("Unless reset, activeDeadlineSeconds takes precedence over backoffLimit.", set()),
    ("activeDeadlineSeconds is set. backoffLimit takes precedence over policy.", set()),
])
def test_explicit_direction_and_negation(sentence, expected):
    q = {"query": "Job 的 activeDeadlineSeconds 优先于 backoffLimit。"}
    row = {"text": sentence, "embedding_text": "# Job\n" + sentence}
    assert ranker.relation_directions(q, row) == expected


def test_open_question_does_not_promote_conflicting_directions():
    sentences = ["General information.",
                 "activeDeadlineSeconds takes precedence over backoffLimit.",
                 "backoffLimit takes precedence over activeDeadlineSeconds."]
    rows = [{"text": s, "embedding_text": "# Job\n" + s} for s in sentences]
    q = {"query": "Job 的运行期限和重试上限哪个优先？", "rerank": [0, 1, 2]}
    assert ranker.reorder(q, rows, ("relation",)) == [0, 1, 2]
    q["rerank"] = [0, 1]
    assert ranker.reorder(q, rows, ("relation",)) == [1, 0]
