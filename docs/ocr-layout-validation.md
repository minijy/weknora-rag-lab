# OCR layout validation status

OCR text regions retain image-relative coordinates. Chart category, year,
metric and value links are hypotheses marked `needs_review`, not verified
facts. DOCX and inline HTML images use the configured OCR service; native
document page coordinates are not invented for these formats. Docling remains
an experimental, opt-in parser.

## Known limitation: PDF figure repeatability

The latest CPU pipeline comparison uploaded the same complex PDF, DOCX and HTML
materials through HTTP. Each measured round contained 12 tasks (four copies per
format), with embedding worker pools of 8 and 16. All 24 tasks finished and all
expected vector-index records were present. Each round made 80 real PP-OCR
calls. Throughput was approximately 5.60 and 5.37 documents/minute respectively;
these single-round observations are not a production capacity guarantee.

The strict end-to-end output consistency check did **not** pass for PDF. In the
16-worker round, three of four PDF outputs differed from the reference: two
had changed figure-image assets/references with unchanged recognized text, and
one additionally recognized `9 558` as `9558` with a small OCR-box change. The
corresponding image dimensions were unchanged but their decoded RGB pixels
differed. An older 5-worker result already contained one of these image-asset
variants; this does not establish that increasing embedding concurrency causes
the problem. The specific image-generation cause remains unresolved.

DOCX and HTML text/OCR outputs matched across the two rounds. Identical stored
image inputs had matching OCR text and coordinates. Model artifact hashes and
chunking configuration were unchanged.

PDF documents that require review remain blocked from retrieval until reviewed.
No release or automatic approval was performed. This repository update preserves
the experimental switch and review gates; it does not treat processing completion
as quality approval. Further PDF image-repeatability work should use a general
fix and original-document regression checks, not page-specific exceptions.
