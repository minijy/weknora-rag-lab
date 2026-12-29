# Per-upload experimental Docling layout

The upload/reparse confirmation dialog exposes an opt-in PDF option under parser settings. Default off. It stores `parser_engine_overrides.pdf_docling_layout=true` with the document processing options; it is not a workspace-wide change. Non-PDF files keep their existing route. The server routes opted-in PDFs through builtin DocReader's explicit Docling adapter even when the knowledge base has another PDF engine configured.

Use for native-text PDFs with complex columns, side-by-side descriptions/citations and borderless tables. Not intended for scanned/image-only PDFs. It is mutually exclusive with force-scanned processing. This path uses Docling native output, not the unaccepted experimental native-text/Docling-geometry fusion prototype.

Known limitations observed locally: missing footnotes and Chinese article-number reordering. The dialog warns about both; compare the result with the original before relying on it. It is not promoted to the default parser. Table text and ordinary text are exported with original PDF page/bbox provenance; this is item-level provenance, not exact character-level alignment.

Deployment requires an isolated installed Docling Python environment and `DOCREADER_DOCLING_PYTHON` set by the server operator. No executable path or API credential is accepted from upload parameters. Existing cached models are used offline. A subprocess isolates dependency conflicts and is bounded by a 240-second timeout (Docling's document timeout is 180 seconds). Missing configuration or incomplete conversion fails explicitly, with no hidden fallback to another parser.

Verified locally with Docling 2.65.0, Heron and TableFormer on CPU, OCR disabled. Versions with a different API need compatibility validation. No per-document installation or model download is triggered by the upload request. New files and explicit reparses honor the switch; existing stored chunks are not automatically regenerated.
