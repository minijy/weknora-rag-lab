"""Freeze professional documents from PDF text layers, DocReader HTML and UTF-8."""
import argparse
import hashlib
import io
import json
import os
from pathlib import Path

import grpc
from lxml import html
from pypdf import PdfReader, PdfWriter

from docreader.proto import docreader_pb2 as messages
from docreader.proto import docreader_pb2_grpc as service


def digest(data):
    return hashlib.sha256(data).hexdigest()


def prepare(source, original):
    fmt = source["format"]
    if fmt == "pdf":
        reader = PdfReader(io.BytesIO(original))
        first, last = source.get("pages", (1, len(reader.pages)))
        if not 1 <= first <= last <= len(reader.pages) or last - first >= 20:
            raise ValueError(f'{source["id"]}: choose at most 20 valid pages')
        details = {"source_pages": len(reader.pages), "parsed_pages": [first, last]}
        if first == 1 and last == len(reader.pages):
            return original, details
        writer = PdfWriter()
        writer.append(reader, pages=(first - 1, last))
        selected = io.BytesIO()
        writer.write(selected)
        return selected.getvalue(), details
    if fmt == "html":
        tree = html.fromstring(original.decode("utf-8"))
        for node in tree.xpath("//script|//style|//button"):
            node.drop_tree()
        nodes = tree.xpath(source["xpath"])
        if not nodes:
            raise ValueError(f'{source["id"]}: source body not found')
        body = b"\n".join(html.tostring(node, encoding="utf-8", with_tail=False) for node in nodes)
        return b'<html><meta charset="utf-8"><body>' + body + b"</body></html>", {}
    return original, {}


def main():
    cli = argparse.ArgumentParser(description=__doc__)
    cli.add_argument("--sources", type=Path, required=True)
    cli.add_argument("--raw", type=Path, required=True)
    cli.add_argument("--out", type=Path, required=True)
    cli.add_argument("--address", default="127.0.0.1:50051")
    cli.add_argument("--native-docreader", action="store_true", help="Use DocReader for native PDF and table extraction")
    args = cli.parse_args()
    corpus = args.out / "corpus"
    corpus.mkdir(parents=True, exist_ok=True)
    provenance = []
    token = os.environ.get("GRPC_AUTH_TOKEN")
    headers = (("authorization", f"Bearer {token}"),) if token else ()
    with grpc.insecure_channel(args.address) as channel:
        client = service.DocReaderStub(channel)
        for source in json.loads(args.sources.read_text(encoding="utf-8")):
            doc, fmt = source["id"], source["format"]
            original = (args.raw / f"{doc}.{fmt}").read_bytes()
            data, details = prepare(source, original)
            parse_details = {}
            if fmt == "txt":
                markdown = data.decode("utf-8-sig").strip() + "\n"
                parse_details["parser"] = "UTF-8 plain-text extraction"
            elif fmt == "pdf" and not args.native_docreader:
                reader = PdfReader(io.BytesIO(data))
                pages = [page.extract_text(extraction_mode="layout").strip() for page in reader.pages]
                if any(not page for page in pages):
                    raise ValueError(f"{doc}: PDF contains a page without an extractable text layer")
                markdown = "\n\n".join(pages) + "\n"
                parse_details.update(parser="pypdf native text with layout", pages_with_text=len(pages))
            else:
                req = messages.ReadRequest(file_content=data, file_name=f"{doc}.{fmt}", file_type=fmt)
                frames = client.ReadStream(req, metadata=headers, timeout=100)
                response = next(frames).meta
                if response.error or not response.markdown_content.strip():
                    raise ValueError(f'{doc}: {response.error or "no parsed text"}')
                for _ in frames:
                    pass
                markdown = response.markdown_content.strip() + "\n"
                parse_details.update(parser="DocReader", image_count=response.image_count,
                                     pages_with_text=response.metadata.get("text_page_count"),
                                     scanned_pages=response.metadata.get("scanned_page_count"),
                                     ruled_tables=int(response.metadata.get("pdf_ruled_table_count", "0")),
                                     ruled_table_rows=int(response.metadata.get("pdf_ruled_table_row_count", "0")))
            payload = markdown.encode("utf-8")
            (corpus / f"{doc}.md").write_bytes(payload)
            run = {**source, **details, "source_sha256": digest(original), "parser_input_sha256": digest(data),
                   "parsed_sha256": digest(payload), "characters": len(markdown), **parse_details,
                   "markdown_tables": sum(line.startswith("|") and "---" in line for line in markdown.splitlines())}
            provenance.append(run)
            print(doc, fmt, run["characters"], details, flush=True)
    (args.out / "corpus-provenance.json").write_text(json.dumps(provenance, ensure_ascii=False, indent=2) + "\n")
    print("frozen", len(provenance), "parsed documents", flush=True)


if __name__ == "__main__":
    main()
