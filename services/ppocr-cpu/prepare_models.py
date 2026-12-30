"""Download fixed PP-OCR ONNX artifacts; no tokens, no model substitutions."""
import argparse
import hashlib
import json
from pathlib import Path
import urllib.request

LOCK = Path(__file__).with_name('models.lock.json')

def verify_models(directory):
    entries = json.loads(LOCK.read_text())['artifacts']
    for entry in entries.values():
        path = directory / entry['file']
        if not path.is_file() or hashlib.sha256(path.read_bytes()).hexdigest() != entry['sha256']:
            raise ValueError(f"Missing or corrupt model: {entry['file']}; run prepare_models.py")
    return entries

def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--model-dir', type=Path, required=True)
    args = parser.parse_args()
    args.model_dir.mkdir(parents=True, exist_ok=True)
    for entry in json.loads(LOCK.read_text())['artifacts'].values():
        dest = args.model_dir / entry['file']
        if dest.exists() and hashlib.sha256(dest.read_bytes()).hexdigest() == entry['sha256']:
            print('Verified', dest.name, flush=True)
            continue
        tmp = dest.with_suffix('.download')
        req = urllib.request.Request(entry['url'], headers={'User-Agent': 'WeKnora-local-OCR/1.0'})
        with urllib.request.urlopen(req, timeout=120) as response, tmp.open('wb') as out:
            size = 0
            while block := response.read(1024 * 1024):
                size += len(block)
                if size > 128 * 1024 * 1024:
                    raise ValueError('Model download exceeds 128 MiB')
                out.write(block)
        if hashlib.sha256(tmp.read_bytes()).hexdigest() != entry['sha256']:
            tmp.unlink(missing_ok=True)
            raise ValueError(f"Model checksum mismatch: {dest.name}")
        tmp.replace(dest)
        print('Downloaded and verified', dest.name, size, flush=True)
    verify_models(args.model_dir)

if __name__ == '__main__':
    main()
