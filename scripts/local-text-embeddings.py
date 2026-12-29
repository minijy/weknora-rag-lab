"""Serve a cached multilingual E5 model on loopback for WeKnora Lite."""
import argparse
import json
from http.server import BaseHTTPRequestHandler, HTTPServer

import torch
from transformers import AutoModel, AutoTokenizer


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--port", type=int, default=11435)
    parser.add_argument("--model", default="intfloat/multilingual-e5-small")
    parser.add_argument("--device", choices=("cpu", "cuda", "auto"), default="cpu")
    parser.add_argument("--allow-download", action="store_true", help="Allow downloading model files")
    parser.add_argument("--revision", help="Pin model files to a Hugging Face commit")
    args = parser.parse_args()
    device = "cuda" if args.device == "auto" and torch.cuda.is_available() else args.device
    if device == "auto":
        device = "cpu"
    if device == "cuda" and not torch.cuda.is_available():
        parser.error("CUDA is not available in this PyTorch environment")
    options = {"local_files_only": not args.allow_download, "revision": args.revision}
    torch.set_num_threads(2)
    tokenizer = AutoTokenizer.from_pretrained(args.model, **options)
    model = AutoModel.from_pretrained(args.model, **options).to(device).eval()

    class Handler(BaseHTTPRequestHandler):
        def reply(self, status, payload):
            raw = json.dumps(payload).encode()
            self.send_response(status)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(raw)))
            self.end_headers()
            self.wfile.write(raw)

        def do_GET(self):
            if self.path == "/v1/models":
                self.reply(200, {"object": "list", "data": [{"id": args.model, "object": "model"}]})
            else:
                self.reply(404, {"error": {"message": "Unknown route"}})

        def do_POST(self):
            if self.path != "/v1/embeddings":
                self.reply(404, {"error": {"message": "Unknown route"}})
                return
            try:
                length = int(self.headers.get("Content-Length", "0"))
                if not 0 < length <= 4 * 1024 * 1024:
                    raise ValueError("Invalid request size")
                payload = json.loads(self.rfile.read(length))
                if payload.get("model") != args.model:
                    raise ValueError("Select the cached embedding model")
                inputs = payload["input"]
                if isinstance(inputs, str):
                    inputs = [inputs]
                if not isinstance(inputs, list) or not 0 < len(inputs) <= 256 or not all(isinstance(x, str) for x in inputs):
                    raise ValueError("Expected 1 to 256 text inputs")
            except (KeyError, ValueError, TypeError) as exc:
                self.reply(400, {"error": {"message": str(exc)}})
                return
            vectors = []
            tokens = 0
            with torch.inference_mode():
                for start in range(0, len(inputs), 16):
                    texts = inputs[start:start + 16]
                    # WeKnora's OpenAI client sends plain text. Keep the same
                    # E5 prefix for storage and query to preserve their space.
                    texts = [x if x.startswith(("query: ", "passage: ")) else "passage: " + x for x in texts]
                    batch = tokenizer(texts, max_length=512, padding=True, truncation=True, return_tensors="pt").to(device)
                    mask = batch["attention_mask"]
                    tokens += int(mask.sum())
                    hidden = model(**batch).last_hidden_state
                    pooled = (hidden * mask.unsqueeze(-1)).sum(dim=1) / mask.sum(dim=1, keepdim=True)
                    vectors.extend(torch.nn.functional.normalize(pooled, dim=1).cpu().tolist())
            self.reply(200, {
                "model": args.model,
                "object": "list",
                "data": [{"object": "embedding", "index": i, "embedding": v} for i, v in enumerate(vectors)],
                "usage": {"prompt_tokens": tokens, "total_tokens": tokens},
            })

    with HTTPServer(("127.0.0.1", args.port), Handler) as server:
        print(f"Serving {args.model} on {device} at 127.0.0.1:{args.port}", flush=True)
        server.serve_forever()


if __name__ == "__main__":
    main()
