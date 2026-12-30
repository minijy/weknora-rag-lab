"""Benchmark frozen PDF-page images via HTTP; PDF text is only a proxy reference."""
import argparse
import base64
import hashlib
import json
from pathlib import Path
import statistics
import time
import unicodedata
import urllib.request
from rapidfuzz.distance import Levenshtein


def normalize(text):
    return ''.join(unicodedata.normalize('NFKC', text).split())


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--manifest', required=True, type=Path)
    parser.add_argument('--output', required=True, type=Path)
    parser.add_argument('--endpoint', default='http://127.0.0.1:18458/ocr')
    args = parser.parse_args()
    args.output.mkdir(parents=True, exist_ok=True)
    rows = []
    for sample in json.loads(args.manifest.read_text()):
        image = Path(sample['image']).read_bytes()
        if hashlib.sha256(image).hexdigest() != sample['image_sha256']:
            raise ValueError('Frozen sample changed')
        payload = json.dumps({'file': base64.b64encode(image).decode(), 'fileType': 1, 'visualize': False}).encode()
        req = urllib.request.Request(args.endpoint, payload, {'Content-Type': 'application/json'})
        started = time.perf_counter()
        with urllib.request.urlopen(req, timeout=180) as response:
            result = json.load(response)
        elapsed = time.perf_counter() - started
        text = '\n'.join(result['result']['ocrResults'][0]['prunedResult']['rec_texts'])
        (args.output / (sample['id'] + '.ocr.txt')).write_text(text)
        (args.output / (sample['id'] + '.response.json')).write_text(json.dumps(result, ensure_ascii=False, indent=2))
        reference = normalize(Path(sample['reference']).read_text())
        recognized = normalize(text)
        row = {**sample, 'http_seconds': elapsed, 'inference_seconds': result['elapsed_seconds'],
               'ocr_chars': len(text), 'normalized_reference_chars': len(reference)}
        if sample['reference_kind'] == 'native_pdf_text':
            distance = Levenshtein.distance(reference, recognized)
            row.update(edit_distance=distance, character_error_rate=distance / len(reference) if reference else None)
        rows.append(row)
        (args.output / 'per-page.json').write_text(json.dumps(rows, ensure_ascii=False, indent=2))
        print(sample['id'], round(elapsed, 3), 's', len(text), 'chars',
              'CER=' + str(round(row['character_error_rate'], 4)) if 'character_error_rate' in row else 'manual review', flush=True)
    summary = {'sample_pages': len(rows), 'documents': len({x['document_id'] for x in rows}),
               'model': 'PP-OCRv5 mobile', 'backend': 'RapidOCR ONNX Runtime', 'device': 'CPU',
               'threads': 2, 'concurrency': 1, 'timing_excludes_pdf_rendering': True, 'languages': {}}
    for lang in ['zh', 'en']:
        selected = [x for x in rows if x['language'] == lang]
        times = sorted(x['http_seconds'] for x in selected)
        refs = [x for x in selected if 'edit_distance' in x]
        summary['languages'][lang] = {'pages': len(selected), 'median_seconds': statistics.median(times),
            'mean_seconds': statistics.mean(times), 'max_seconds': max(times),
            'proxy_reference_pages': len(refs), 'weighted_character_error_rate':
            sum(x['edit_distance'] for x in refs) / sum(x['normalized_reference_chars'] for x in refs) if refs else None}
    summary['total_http_seconds'] = sum(x['http_seconds'] for x in rows)
    summary['note'] = 'Text-layer proxy CER includes reading-order and PDF extraction differences; not human-labeled accuracy.'
    (args.output / 'summary.json').write_text(json.dumps(summary, ensure_ascii=False, indent=2))
    print(json.dumps(summary, ensure_ascii=False), flush=True)

if __name__ == '__main__':
    main()
