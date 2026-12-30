"""Loopback PP-OCRv5 CPU HTTP service. Compatible with WeKnora's PaddleOCR adapter.

This serves PP-OCR model weights through RapidOCR/ONNX Runtime; it is not the
PaddlePaddle official serving process. Startup requires pre-verified local models.
"""
import argparse
import base64
import binascii
import io
import json
import os
from pathlib import Path
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from prepare_models import verify_models

MAX_IMAGE_BYTES = 32 * 1024 * 1024
MAX_JSON_BYTES = 44 * 1024 * 1024
MAX_PIXELS = 24_000_000


def decode_image(payload):
    from PIL import Image
    if payload.get('fileType', 1) != 1:
        raise ValueError('Only fileType=1 image requests are supported; PDF pages are rendered by WeKnora')
    encoded = payload.get('file')
    if not isinstance(encoded, str) or not encoded or len(encoded) > MAX_JSON_BYTES:
        raise ValueError('file must be image bytes encoded as Base64; URLs are not accepted')
    try:
        data = base64.b64decode(encoded, validate=True)
    except (binascii.Error, ValueError):
        raise ValueError('Invalid Base64 image') from None
    if not data or len(data) > MAX_IMAGE_BYTES:
        raise ValueError('Image exceeds 32 MiB or is empty')
    try:
        with Image.open(io.BytesIO(data)) as image:
            if image.width * image.height > MAX_PIXELS:
                raise ValueError('Image exceeds 24 million pixels')
            image.load()
            return image.convert('RGB')
    except (OSError, Image.DecompressionBombError):
        raise ValueError('Unsupported or corrupt image') from None


def load_engine(model_dir, threads):
    from rapidocr import RapidOCR, EngineType, ModelType, OCRVersion
    entries = verify_models(model_dir)
    params = {
        'Global.model_root_dir': str(model_dir),
        'EngineConfig.onnxruntime.intra_op_num_threads': threads,
        'EngineConfig.onnxruntime.inter_op_num_threads': 1,
        'EngineConfig.onnxruntime.use_cuda': False,
        'EngineConfig.onnxruntime.use_coreml': False,
        'EngineConfig.onnxruntime.use_dml': False,
        'EngineConfig.onnxruntime.use_cann': False,
    }
    for kind, key in [('Det', 'det'), ('Cls', 'cls'), ('Rec', 'rec')]:
        params.update({f'{kind}.engine_type': EngineType.ONNXRUNTIME,
                       f'{kind}.model_type': ModelType.MOBILE,
                       f'{kind}.ocr_version': OCRVersion.PPOCRV5,
                       f'{kind}.lang_type': 'multi' if key in ('det', 'cls') else 'ch',
                       f'{kind}.model_path': str(model_dir / entries[key]['file'])})
    started = time.perf_counter()
    engine = RapidOCR(params=params)
    return engine, time.perf_counter() - started


class OCRServer(ThreadingHTTPServer):
    daemon_threads = True
    request_queue_size = 4

    def __init__(self, address, engine, startup_seconds, threads):
        self.engine = engine
        self.startup_seconds = startup_seconds
        self.threads = threads
        self.inference_slot = threading.BoundedSemaphore(1)
        self.connection_slots = threading.BoundedSemaphore(4)
        self.metrics_lock = threading.Lock()
        self.calls = 0
        self.inference_seconds = 0.0
        super().__init__(address, Handler)

    def process_request(self, request, client_address):
        if not self.connection_slots.acquire(blocking=False):
            try:
                request.sendall(b'HTTP/1.1 503 Service Unavailable\r\nContent-Length: 0\r\nConnection: close\r\n\r\n')
            finally:
                self.shutdown_request(request)
            return
        try:
            super().process_request(request, client_address)
        except Exception:
            self.connection_slots.release()
            raise

    def process_request_thread(self, request, client_address):
        try:
            super().process_request_thread(request, client_address)
        finally:
            self.connection_slots.release()


class Handler(BaseHTTPRequestHandler):
    protocol_version = 'HTTP/1.1'

    def setup(self):
        super().setup()
        self.connection.settimeout(15)

    def log_message(self, *_):
        pass  # Never log document bytes, text, request bodies or credentials.

    def respond(self, status, body):
        encoded = json.dumps(body, ensure_ascii=False).encode()
        self.send_response(status)
        self.send_header('Content-Type', 'application/json; charset=utf-8')
        self.send_header('Content-Length', str(len(encoded)))
        self.send_header('Connection', 'close')
        self.end_headers()
        self.close_connection = True
        try:
            self.wfile.write(encoded)
        except (BrokenPipeError, ConnectionResetError):
            pass

    def do_GET(self):
        if self.path != '/health':
            return self.respond(404, {'error': 'Not found'})
        with self.server.metrics_lock:
            counts = {'calls': self.server.calls, 'inference_seconds': self.server.inference_seconds}
        self.respond(200, {'status': 'ready', 'model': 'PP-OCRv5 mobile', 'backend': 'RapidOCR ONNX Runtime',
                           'device': 'cpu', 'threads': self.server.threads, 'concurrency': 1,
                           'startup_seconds': self.server.startup_seconds, **counts})

    def do_POST(self):
        if self.path != '/ocr':
            return self.respond(404, {'errorCode': 404, 'errorMsg': 'Not found'})
        try:
            size = int(self.headers.get('Content-Length', '0'))
            if not 0 < size <= MAX_JSON_BYTES or self.headers.get('Transfer-Encoding'):
                return self.respond(413, {'errorCode': 413, 'errorMsg': 'Invalid or oversized request'})
            if not self.headers.get('Content-Type', '').startswith('application/json'):
                return self.respond(415, {'errorCode': 415, 'errorMsg': 'Use application/json'})
            payload = json.loads(self.rfile.read(size))
            if not isinstance(payload, dict):
                raise ValueError('JSON object required')
            image = decode_image(payload)
        except (ValueError, TimeoutError):
            return self.respond(400, {'errorCode': 400, 'errorMsg': 'Invalid image request'})
        if not self.server.inference_slot.acquire(timeout=0.1):
            return self.respond(429, {'errorCode': 429, 'errorMsg': 'OCR busy; retry later'})
        try:
            start = time.perf_counter()
            result = self.server.engine(image)
            elapsed = time.perf_counter() - start
            texts = list(result.txts) if result.txts is not None else []
            scores = [float(x) for x in result.scores] if result.scores is not None else []
            boxes = result.boxes.tolist() if result.boxes is not None else []
            with self.server.metrics_lock:
                self.server.calls += 1
                self.server.inference_seconds += elapsed
            self.respond(200, {'errorCode': 0, 'errorMsg': '', 'result': {'ocrResults': [
                {'prunedResult': {'rec_texts': texts, 'rec_scores': scores, 'dt_polys': boxes}}
            ]}, 'elapsed_seconds': elapsed})
        except Exception as error:
            print(json.dumps({'event': 'inference_failed', 'error_type': type(error).__name__}), flush=True)
            self.respond(500, {'errorCode': 500, 'errorMsg': 'OCR inference failed'})
        finally:
            self.server.inference_slot.release()


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--model-dir', required=True, type=Path)
    parser.add_argument('--port', type=int, default=18458)
    parser.add_argument('--threads', type=int, default=2)
    args = parser.parse_args()
    if not 1 <= args.threads <= 8:
        parser.error('threads must be between 1 and 8')
    os.environ.setdefault('OMP_NUM_THREADS', str(args.threads))
    engine, elapsed = load_engine(args.model_dir.resolve(), args.threads)
    server = OCRServer(('127.0.0.1', args.port), engine, elapsed, args.threads)
    print(json.dumps({'event': 'ready', 'port': args.port, 'device': 'cpu', 'startup_seconds': elapsed}), flush=True)
    try:
        server.serve_forever()
    except KeyboardInterrupt:
        pass
    finally:
        server.server_close()

if __name__ == '__main__':
    main()
