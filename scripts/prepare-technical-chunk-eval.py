"""Freeze native WeKnora parse output for the technical corpus."""
import argparse
import importlib
import json
from pathlib import Path
import subprocess

from docreader.parser import Parser

from_professional = importlib.import_module("prepare-professional-chunk-eval")


def main():
    cli = argparse.ArgumentParser(description=__doc__)
    cli.add_argument("--sources", type=Path, required=True)
    cli.add_argument("--raw", type=Path, required=True)
    cli.add_argument("--out", type=Path, required=True)
    cli.add_argument("--builtin", type=Path, required=True)
    args = cli.parse_args()
    corpus = args.out / "corpus"
    corpus.mkdir(parents=True, exist_ok=True)
    sources = json.loads(args.sources.read_text())
    parser = Parser()
    provenance = []
    for source in sources:
        fmt, ident = source["format"], source["id"]
        filename = f"{ident}.{fmt}"
        raw = (args.raw / filename).read_bytes()
        if fmt in ("pdf", "html"):
            data, details = from_professional.prepare(source, raw)
            result = parser.parse_file(filename, fmt, data)
            text = result.content
            details.update(parser="DocReader", images=len(result.images or {}),
                           positioned_blocks=len(result.source_blocks or []), metadata=result.metadata)
        else:
            output = subprocess.run([str(args.builtin.resolve()), "-parse-format", fmt],
                                    input=raw, capture_output=True, check=True)
            text, data = output.stdout.decode("utf-8"), raw
            details = {"parser": "Go SimpleFormatReader"}
        if not text.strip():
            raise ValueError(f"Empty parser result for {ident}")
        text = text.strip("\n") + "\n"
        payload = text.encode()
        (corpus / f"{ident}.md").write_bytes(payload)
        provenance.append({**source, **details, "characters": len(text),
                           "source_sha256": from_professional.digest(raw),
                           "parser_input_sha256": from_professional.digest(data),
                           "parsed_sha256": from_professional.digest(payload)})
        print(ident, len(text), details.get("images", 0), flush=True)
    (args.out / "corpus-provenance.json").write_text(json.dumps(provenance, ensure_ascii=False, indent=2) + "\n")


if __name__ == "__main__":
    main()
