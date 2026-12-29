#!/usr/bin/env bash
# Run a loopback embedding service and the local legal-text benchmark.
set -euo pipefail

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
project_dir="$(dirname -- "$script_dir")"
eval_python="${WEKNORA_EVAL_PYTHON:-python3}"
eval_model="${WEKNORA_EVAL_MODEL:-intfloat/multilingual-e5-small}"
eval_device="${WEKNORA_EVAL_DEVICE:-cuda}"
eval_port="${WEKNORA_EVAL_PORT:-11436}"
eval_dataset="${WEKNORA_EVAL_DATASET:-$project_dir/testdata/legal_chunk_eval}"
eval_out="${WEKNORA_EVAL_OUT:-$project_dir/.local-runtime/chunk-eval/results}"
eval_chunker="${WEKNORA_EVAL_CHUNKER:-$project_dir/bin/weknora-chunker}"

mkdir -p "$eval_out"
if [[ ! -x "$eval_chunker" ]]; then
    printf 'Build or supply the splitter at %s\n' "$eval_chunker" >&2
    exit 1
fi
# Reject an existing listener so results cannot silently come from a different model.
"$eval_python" - "$eval_port" <<'PY'
import socket
import sys
with socket.socket() as check:
    check.bind(("127.0.0.1", int(sys.argv[1])))
PY

model_args=()
eval_revision="${WEKNORA_EVAL_REVISION:-}"
if [[ -z "$eval_revision" && "$eval_model" == intfloat/multilingual-e5-small ]]; then
    eval_revision=614241f622f53c4eeff9890bdc4f31cfecc418b3
fi
if [[ -n "$eval_revision" ]]; then
    model_args+=(--revision "$eval_revision")
fi
if [[ "${WEKNORA_EVAL_ALLOW_DOWNLOAD:-0}" == 1 ]]; then
    model_args+=(--allow-download)
fi
"$eval_python" "$script_dir/local-text-embeddings.py" --model "$eval_model" --device "$eval_device" \
    --port "$eval_port" "${model_args[@]}" > "$eval_out/embedding.log" 2>&1 &
embedding_pid=$!
trap 'kill "$embedding_pid" 2>/dev/null || true; wait "$embedding_pid" 2>/dev/null || true' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

"$eval_python" - "$eval_port" "$embedding_pid" <<'PY'
import os
import time
import sys
import urllib.request

port, pid = map(int, sys.argv[1:])
deadline = time.monotonic() + 600
while time.monotonic() < deadline:
    try:
        os.kill(pid, 0)
        with urllib.request.urlopen(f"http://127.0.0.1:{port}/v1/models", timeout=1):
            break
    except ProcessLookupError:
        raise SystemExit("Embedding service exited; check embedding.log")
    except OSError:
        time.sleep(1)
else:
    raise SystemExit("Embedding startup timed out; check embedding.log")
PY

"$eval_python" "$script_dir/evaluate-legal-chunks.py" \
    --base-url "http://127.0.0.1:$eval_port/v1" --model "$eval_model" \
    --dataset "$eval_dataset" --chunker "$eval_chunker" --out "$eval_out" "$@"
