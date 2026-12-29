import unittest

import yaml

from test_app_storage import render


class AppAutoscalingTests(unittest.TestCase):
    def documents(self, values=None):
        result = render(values)
        self.assertEqual(result.returncode, 0, result.stderr)
        return [doc for doc in yaml.safe_load_all(result.stdout) if doc]

    def test_disabled_by_default(self):
        docs = self.documents()
        self.assertFalse(any(doc["kind"] == "HorizontalPodAutoscaler" for doc in docs))
        app = next(doc for doc in docs if doc["metadata"]["name"] == "audit-weknora-app"
                   and doc["kind"] == "Deployment")
        self.assertEqual(app["spec"]["replicas"], 1)

    def test_targets_actual_deployment_with_shared_storage(self):
        docs = self.documents({
            "app": {"autoscaling": {"enabled": True, "queryLatency": {"enabled": True}}},
            "dataFiles": {"persistence": {"accessModes": ["ReadWriteMany"]}},
        })
        hpa = next(doc for doc in docs if doc["kind"] == "HorizontalPodAutoscaler")
        app = next(doc for doc in docs if doc["kind"] == "Deployment" and
                   doc["metadata"]["name"] == hpa["spec"]["scaleTargetRef"]["name"])
        self.assertEqual(hpa["metadata"]["namespace"], app["metadata"]["namespace"])
        self.assertNotIn("replicas", app["spec"])
        self.assertEqual(hpa["spec"]["minReplicas"], 2)
        self.assertEqual(hpa["spec"]["maxReplicas"], 10)
        cpu, memory, latency = hpa["spec"]["metrics"]
        self.assertEqual(cpu["resource"]["target"]["averageUtilization"], 70)
        self.assertEqual(memory["resource"]["target"]["averageUtilization"], 80)
        self.assertEqual(latency["pods"]["metric"]["name"], "rag_query_latency_seconds")
        self.assertEqual(latency["pods"]["target"]["averageValue"], "300m")

    def test_object_storage_without_pvc_uses_resource_metrics_only(self):
        docs = self.documents({
            "app": {"autoscaling": {"enabled": True}, "env": {"STORAGE_TYPE": "s3"}},
            "dataFiles": {"persistence": {"enabled": False}},
        })
        hpa = next(doc for doc in docs if doc["kind"] == "HorizontalPodAutoscaler")
        self.assertEqual([m["type"] for m in hpa["spec"]["metrics"]], ["Resource", "Resource"])

    def test_rejects_single_writer_claim(self):
        result = render({"app": {"autoscaling": {"enabled": True}}})
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("requires ReadWriteMany", result.stderr)

    def test_rejects_local_stream_state_with_multiple_replicas(self):
        result = render({
            "app": {"autoscaling": {"enabled": True}, "env": {"STREAM_MANAGER_TYPE": "memory"}},
            "dataFiles": {"persistence": {"accessModes": ["ReadWriteMany"]}},
        })
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("requires Redis-backed stream state", result.stderr)
