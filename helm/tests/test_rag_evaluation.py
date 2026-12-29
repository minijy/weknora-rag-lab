import unittest

import yaml

from test_app_storage import render


class ScheduledRAGEvaluationTests(unittest.TestCase):
    def test_disabled_by_default(self):
        result = render()
        self.assertEqual(result.returncode, 0, result.stderr)
        resources = [doc for doc in yaml.safe_load_all(result.stdout) if doc]
        self.assertFalse(any(doc["kind"] == "CronJob" for doc in resources))

    def test_requires_frozen_dataset(self):
        result = render({"app": {"scheduledEvaluation": {"enabled": True, "datasetID": "default"}}})
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("must reference a frozen evaluation dataset", result.stderr)

    def test_uses_secret_and_prevents_overlapping_jobs(self):
        result = render({
            "fullnameOverride": "weknora-" + "x" * 60,
            "app": {"scheduledEvaluation": {
                "enabled": True,
                "baseURL": "http://app:8080",
                "datasetID": "fixture-dataset",
                "secretName": "evaluation-secret",
            }},
        })
        self.assertEqual(result.returncode, 0, result.stderr)
        resources = [doc for doc in yaml.safe_load_all(result.stdout) if doc]
        job = next(doc for doc in resources if doc["kind"] == "CronJob")
        self.assertLessEqual(len(job["metadata"]["name"]), 52)
        self.assertEqual(job["spec"]["concurrencyPolicy"], "Forbid")
        spec = job["spec"]["jobTemplate"]["spec"]
        self.assertEqual(spec["backoffLimit"], 0)
        pod = spec["template"]["spec"]
        container = pod["containers"][0]
        env = {item["name"]: item for item in container["env"]}
        self.assertEqual(env["WEKNORA_EVAL_DATASET_ID"]["value"], "fixture-dataset")
        self.assertEqual(env["WEKNORA_EVAL_API_KEY"]["valueFrom"]["secretKeyRef"]["name"], "evaluation-secret")
        volume_name = pod["volumes"][0]["configMap"]["name"]
        runner = next(doc for doc in resources if doc["kind"] == "ConfigMap" and doc["metadata"]["name"] == volume_name)
        compile(runner["data"]["evaluate.py"], "evaluate.py", "exec")
