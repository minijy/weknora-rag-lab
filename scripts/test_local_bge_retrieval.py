import importlib.util
import unittest
from pathlib import Path

spec = importlib.util.spec_from_file_location("bge", Path(__file__).with_name("local-bge-retrieval.py"))
bge = importlib.util.module_from_spec(spec)
spec.loader.exec_module(bge)


class Contract(unittest.TestCase):
    def test_embedding_keeps_both_languages_verbatim(self):
        texts = ["原问题 GDPR?", "Original 中文 evidence"]
        for role in ("query", "document"):
            self.assertEqual(texts, bge.inputs({"model": bge.EMBED_MODEL, "input": texts, "input_type": role}))

    def test_missing_role_wrong_model_and_large_pool_rejected(self):
        for payload, rank in [({"model": bge.EMBED_MODEL, "input": "text"}, False),
                              ({"model": "old-e5", "input": "text", "input_type": "query"}, False),
                              ({"model": bge.RANK_MODEL, "query": "q", "documents": ["a"]*31}, True)]:
            with self.assertRaises(ValueError): bge.inputs(payload, rank)

    def test_rerank_keeps_original_query_and_batch(self):
        docs = ["中文原文", "English original"]
        self.assertIs(bge.inputs({"model": bge.RANK_MODEL, "query": "原问题?", "documents": docs}, True), docs)

    def test_cache_miss_is_explicit(self):
        backend = bge.Replay.__new__(bge.Replay)
        backend.vectors, backend.scores = {}, {}
        with self.assertRaises(ValueError): backend.embed(["unknown"])
        with self.assertRaises(ValueError): backend.rank("q", ["changed"])

    def test_replay_preserves_batch_dependent_scores(self):
        backend = bge.Replay.__new__(bge.Replay)
        backend.scores = {("q", ("a", "b")): [0.2, 0.4], ("q", ("b", "a")): [0.3, 0.1]}
        self.assertEqual([0.2,0.4],backend.rank("q",["a","b"]))
        self.assertEqual([0.3,0.1],backend.rank("q",["b","a"]))


if __name__ == "__main__": unittest.main()
