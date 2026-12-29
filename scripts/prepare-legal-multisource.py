"""Freeze DocReader outputs for a multi-source legal retrieval benchmark."""
import argparse
import hashlib
import io
import json
from pathlib import Path

from bs4 import BeautifulSoup
from openpyxl import Workbook
from pypdf import PdfReader

from docreader.parser import Parser


def prepare(source, path):
    data = path.read_bytes()
    fmt = source["format"]
    if fmt == "pdf":
        reader = PdfReader(io.BytesIO(data))
        pages = len(reader.pages)
        if pages > 20:
            raise ValueError(f"{path.name} has {pages} pages; choose a short source")
        return "pdf", data, {"pages": pages}
    soup = BeautifulSoup(data, "html.parser")
    body = soup.select_one(source["selector"])
    if body is None:
        raise ValueError(f"Missing article on {path}")
    if fmt == "html":
        # Only remove site chrome. Preserve the official article's HTML for DocReader.
        return "html", str(body).encode(), {}
    workbook = Workbook()
    sheet = workbook.active
    sheet.title = "免罚清单"
    sheet.append([source["name"]])
    for row in body.find_all("tr"):
        cells = [cell.get_text(" ", strip=True) for cell in row.find_all(["th", "td"], recursive=False)]
        if not cells:
            continue
        if cells[0].isdigit():
            cells[0] = int(cells[0])
        sheet.append(cells)
    output = io.BytesIO()
    workbook.save(output)
    return "xlsx", output.getvalue(), {"original_format": "html table", "field_rows": sheet.max_row - 3}


def main():
    cli = argparse.ArgumentParser(description=__doc__)
    cli.add_argument("--sources", type=Path, required=True)
    cli.add_argument("--raw", type=Path, required=True)
    cli.add_argument("--out", type=Path, required=True)
    args = cli.parse_args()
    corpus = args.out / "corpus"
    corpus.mkdir(parents=True, exist_ok=True)
    parser = Parser()
    runs = []
    for source in json.loads(args.sources.read_text()):
        doc = source["id"]
        ext = "pdf" if source["format"] == "pdf" else "html"
        original = args.raw / f"{doc}.{ext}"
        fmt, data, details = prepare(source, original)
        parsed = parser.parse_file(file_name=f"{doc}.{fmt}", file_type=fmt, content=data)
        markdown = parsed.content.strip()
        if not markdown or recheck_image_only(markdown):
            raise ValueError(f"DocReader produced no searchable text for {doc}")
        dest = corpus / f"{doc}.md"
        dest.write_text(markdown + "\n", encoding="utf-8")
        run = {**source, **details, "docreader_input": fmt, "parser": "builtin",
               "source_sha256": hashlib.sha256(original.read_bytes()).hexdigest(),
               "parsed_sha256": hashlib.sha256(dest.read_bytes()).hexdigest(),
               "characters": len(markdown), "image_count": len(parsed.images)}
        runs.append(run)
        print(doc, fmt, len(markdown), details, flush=True)
    (args.out / "corpus-provenance.json").write_text(json.dumps(runs, ensure_ascii=False, indent=2) + "\n")


def recheck_image_only(markdown):
    return all(not line.strip() or line.lstrip().startswith(("![", "<!--")) for line in markdown.splitlines())


if __name__ == "__main__":
    main()
