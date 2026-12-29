"""Serve local SaT sentence boundaries over loopback for WeKnora auto chunking."""
import argparse
from http.server import BaseHTTPRequestHandler, HTTPServer
import json
from pathlib import Path

from onnxruntime import SessionOptions
from wtpsplit_lite import SaT


def main():
    cli = argparse.ArgumentParser(description=__doc__)
    cli.add_argument("--model", type=Path, required=True)
    cli.add_argument("--tokenizer", type=Path, required=True)
    cli.add_argument("--port", type=int, default=11437)
    args = cli.parse_args()
    options = SessionOptions()
    options.intra_op_num_threads = 2
    options.inter_op_num_threads = 1
    model = SaT(args.model, tokenizer_name_or_path=args.tokenizer,
                ort_providers=["CPUExecutionProvider"], ort_kwargs={"sess_options": options})

    class Handler(BaseHTTPRequestHandler):
        def do_POST(self):
            if self.path != "/split":
                self.send_error(404)
                return
            try:
                size = int(self.headers.get("Content-Length", "0"))
                if not 0 < size <= 256 * 1024:
                    self.send_error(413)
                    return
                text = json.loads(self.rfile.read(size))["text"]
                if not isinstance(text, str) or not text or len(text.encode()) > 64 * 1024:
                    self.send_error(400)
                    return
            except (ValueError, KeyError, TypeError):
                self.send_error(400)
                return
            try:
                segments = list(model.split(text))
            except Exception:
                self.send_error(500)
                return
            body = json.dumps({"segments": segments}, ensure_ascii=False).encode()
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)

    with HTTPServer(("127.0.0.1", args.port), Handler) as server:
        server.serve_forever()


if __name__ == "__main__":
    main()
