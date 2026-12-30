#!/bin/sh
set -eu
SERVICE_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
: "${PPOCR_PYTHON:?Set PPOCR_PYTHON to the isolated environment Python}"
: "${PPOCR_MODEL_DIR:?Set PPOCR_MODEL_DIR to the verified model directory}"
exec "$PPOCR_PYTHON" "$SERVICE_DIR/server.py" --model-dir "$PPOCR_MODEL_DIR" --port "${PPOCR_PORT:-18458}" --threads "${PPOCR_THREADS:-2}"
