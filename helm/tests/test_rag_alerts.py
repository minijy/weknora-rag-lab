import unittest

import yaml

from test_app_storage import render


class RAGAlertsTests(unittest.TestCase):
    def test_disabled_by_default(self):
        result = render()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertNotIn("kind: PrometheusRule", result.stdout)

    def test_requires_an_explicit_scrape_job(self):
        result = render({"app": {"monitoring": {"prometheusRules": {"enabled": True}}}})
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("scrapeJob is required", result.stderr)

    def test_four_alerts_scope_queries_and_preserve_design_windows(self):
        values = {"app": {"monitoring": {"prometheusRules": {
            "enabled": True, "scrapeJob": "weknora-test",
        }}}}
        result = render(values)
        self.assertEqual(result.returncode, 0, result.stderr)
        rule = next(doc for doc in yaml.safe_load_all(result.stdout)
                    if doc and doc["kind"] == "PrometheusRule")
        latency, errors, cache, tokens = rule["spec"]["groups"][0]["rules"]
        self.assertEqual([x["for"] for x in (latency, errors, cache, tokens)],
                         ["5m", "5m", "10m", "1h"])
        for alert in (latency, errors, cache, tokens):
            self.assertIn('job="weknora-test"', alert["expr"])
        self.assertIn("sum by (le)", latency["expr"])
        self.assertIn('status="error"', errors["expr"])
        self.assertIn('status=~"hit|semantic_hit"', cache["expr"])
        self.assertIn("increase(weknora_rag_answer_tokens_total", tokens["expr"])
