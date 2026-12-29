"""Score legal prose boundaries with a cached MiniLM model on loopback."""

import argparse
import json
from http.server import BaseHTTPRequestHandler, HTTPServer

import torch
from transformers import AutoModel, AutoTokenizer


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--port", type=int, default=11437)
    args = parser.parse_args()
    torch.set_num_threads(3)
    name = "sentence-transformers/paraphrase-multilingual-MiniLM-L12-v2"
    revision = "e8f8c211226b894fcb81acc59f3b34ba3efd5f42"
    tokenizer = AutoTokenizer.from_pretrained(name, revision=revision, local_files_only=True)
    model = AutoModel.from_pretrained(name, revision=revision, local_files_only=True).eval()

    def encode(texts):
        vectors = []
        with torch.inference_mode():
            for i in range(0, len(texts), 16):
                inputs = tokenizer(texts[i:i+16], padding=True, truncation=True, max_length=128, return_tensors="pt")
                mask = inputs["attention_mask"].unsqueeze(-1)
                tokens = model(**inputs).last_hidden_state
                pooled = (tokens * mask).sum(1) / mask.sum(1).clamp(min=1)
                vectors.append(torch.nn.functional.normalize(pooled, dim=1))
        return torch.cat(vectors)

    class Handler(BaseHTTPRequestHandler):
        def do_POST(self):
            if self.path != "/boundaries":
                self.send_error(404)
                return
            try:
                size = int(self.headers["Content-Length"])
                if not 0 < size <= 64 * 1024:
                    raise ValueError("invalid request size")
                data = json.loads(self.rfile.read(size))
                text, points = data["text"], data["breaks"]
                if (not isinstance(text, str) or not 0 < len(text.encode()) <= 16 * 1024
                        or not isinstance(points, list) or not 1 <= len(points) <= 96
                        or not all(type(i) is int and 0 < i <= len(text) for i in points)
                        or points != sorted(set(points))):
                    raise ValueError("invalid boundary offsets")
            except (ValueError, KeyError, TypeError):
                self.send_error(400)
                return
            edges = [0, *points, len(text)]
            left = [text[edges[max(0, i-2)]:edges[i]][-500:] for i in range(1, len(points)+1)]
            right = [text[edges[i]:edges[min(i+2, len(edges)-1)]][:500] for i in range(1, len(points)+1)]
            count = len(points)
            vectors = encode(left + right)
            scores = (1 - (vectors[:count] * vectors[count:]).sum(1)).clamp(0, 2)
            body = json.dumps(scores.tolist()).encode()
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            try:
                self.wfile.write(body)
            except (BrokenPipeError, ConnectionResetError):
                pass

    with HTTPServer(("127.0.0.1", args.port), Handler) as server:
        print("ready", flush=True)
        server.serve_forever()


if __name__ == "__main__":
    main()
