import base64
from io import BytesIO
import json
from pathlib import Path
import tempfile
import threading
from types import SimpleNamespace
import unittest
import urllib.error
import urllib.request
from PIL import Image
from server import OCRServer, decode_image
from prepare_models import verify_models


def image_payload():
    out = BytesIO()
    Image.new('RGB', (40, 40), 'white').save(out, format='PNG')
    return {'file': base64.b64encode(out.getvalue()).decode(), 'fileType': 1}


class ServiceTests(unittest.TestCase):
    def setUp(self):
        self.entered = threading.Event()
        self.release = threading.Event()
        self.block = False
        def engine(_):
            self.entered.set()
            if self.block:
                self.release.wait(5)
            return SimpleNamespace(txts=['第七条', 'License £5.78'], scores=[0.99, 0.98], boxes=None)
        self.server = OCRServer(('127.0.0.1', 0), engine, 0, 2)
        self.thread = threading.Thread(target=self.server.serve_forever, daemon=True)
        self.thread.start()
        self.url = 'http://127.0.0.1:' + str(self.server.server_port)

    def tearDown(self):
        self.release.set()
        self.server.shutdown()
        self.server.server_close()
        self.thread.join()

    def post(self, body):
        request = urllib.request.Request(self.url + '/ocr', json.dumps(body).encode(), {'Content-Type':'application/json'})
        try:
            with urllib.request.urlopen(request, timeout=5) as response:
                return response.status, json.load(response)
        except urllib.error.HTTPError as error:
            return error.code, json.load(error)

    def test_actual_paddle_envelope(self):
        status, body = self.post(image_payload())
        self.assertEqual(status, 200)
        self.assertEqual(body['result']['ocrResults'][0]['prunedResult']['rec_texts'], ['第七条', 'License £5.78'])
        with urllib.request.urlopen(self.url + '/health') as response:
            health = json.load(response)
        self.assertEqual(health['device'], 'cpu')
        self.assertEqual(health['calls'], 1)

    def test_no_url_fetch_or_pdf_or_malformed_bytes(self):
        for payload in [{'file':'https://example.invalid/document.png'}, {'file':'??'}, {'file':'', 'fileType':1}, {'fileType':0, **{'file':'YWJj'}}]:
            with self.subTest(payload=payload):
                status, _ = self.post(payload)
                self.assertEqual(status, 400)

    def test_bounded_busy_signal(self):
        self.block = True
        result = []
        worker = threading.Thread(target=lambda: result.append(self.post(image_payload())))
        worker.start()
        self.assertTrue(self.entered.wait(2))
        status, _ = self.post(image_payload())
        self.assertEqual(status, 429)
        self.release.set()
        worker.join(5)
        self.assertEqual(result[0][0], 200)

    def test_missing_models_fail_closed(self):
        with tempfile.TemporaryDirectory() as directory:
            with self.assertRaises(ValueError):
                verify_models(Path(directory))

if __name__ == '__main__':
    unittest.main()
