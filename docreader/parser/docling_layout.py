"""Explicit per-upload experimental Docling path; never silently falls back."""
import json
import os
from pathlib import Path
import subprocess
import tempfile
from docreader.models.document import Document


DOCLING_DOCUMENT_TYPES = {'pdf', 'docx', 'pptx', 'xlsx', 'html', 'htm', 'md', 'markdown', 'csv'}


def parse_docling_layout(content: bytes, file_name: str, file_type: str = 'pdf') -> Document:
    file_type = file_type.lower().lstrip('.')
    if file_type not in DOCLING_DOCUMENT_TYPES:
        raise ValueError('Unsupported Docling document type: ' + file_type)
    extension = {'htm': 'html', 'markdown': 'md'}.get(file_type, file_type)
    python = os.getenv('DOCREADER_DOCLING_PYTHON', '')
    if not python or not Path(python).is_file():
        raise ValueError('Docling layout is not configured on this server (DOCREADER_DOCLING_PYTHON)')
    with tempfile.TemporaryDirectory(prefix='weknora-docling-') as tmp:
        source, output = Path(tmp)/('input.' + extension), Path(tmp)/'result.json'
        source.write_bytes(content)
        result = subprocess.run([python, str(Path(__file__).with_name('docling_worker.py')), str(source), str(output)],
                                capture_output=True, timeout=240, env={**os.environ, 'HF_HUB_OFFLINE': '1'})
        if result.returncode or not output.exists():
            raise ValueError('Docling layout failed; inspect parser service logs. No fallback was used.')
        data = json.loads(output.read_text())
        document = Document(content=data['content'], source_blocks=data['source_blocks'], metadata={
            'parser': 'docling_layout_experimental', 'docling_version': data['version'],
            'docling_input_type': file_type, 'page_count': data['pages'], 'review_recommended': 'true',
            'layout_warning': ('Experimental: footnotes and article order require comparison with the original PDF.' if file_type == 'pdf' else 'Experimental text/table extraction. Embedded media are not extracted; verify source structure and citations. Native page coordinates may be unavailable.'),
        })

        if file_type == 'pdf':
            attach_pdf_embedded_images(document, content, file_name)

        # Keep the engine category on review blocks; furniture is visible
        # evidence, not proof of an OCR error and not silently erased here.
        from docreader.parser.parse_manifest import finalize_parse_manifest
        from docreader.models.parse_manifest import ParseBlock, rebuild_parse_report
        finalize_parse_manifest(document, file_name=file_name, file_type=file_type, parser='docling_layout_experimental', source_content=content)
        for block in document.parse_manifest.blocks:
            matches = [source for source in document.source_blocks
                       if source['start'] <= block.start and source['end'] >= block.end]
            if not matches:
                continue
            attrs = matches[0].get('attributes', {})
            block.attributes.update(attrs)
            label = attrs.get('docling_label')
            if label in ('page_header', 'page_footer', 'footnote'):
                block.kind = label
                block.route = 'docling.' + label
        for i, review in enumerate(data.get('review_only_blocks', [])):
            document.parse_manifest.blocks.append(ParseBlock(
                id=f'docling-review-only-{i}', kind=review['kind'], text=review['text'],
                start=len(document.content), end=len(document.content),
                locator=review['locator'], attributes=review['attributes'], route='docling.review_only',
            ))
        rebuild_parse_report(document.parse_manifest)
        return document


def attach_pdf_embedded_images(document: Document, content: bytes, file_name: str) -> None:
    """Keep native embedded media on the opt-in layout path; never render pages."""
    import pypdfium2 as pdfium
    import pypdfium2.raw as raw
    from docreader.config import CONFIG
    from docreader.parser.pdf_parser import (
        EXTRACT_EMBEDDED_IMAGES, _extract_embedded_images, _normalize_image_quality,
    )
    if not EXTRACT_EMBEDDED_IMAGES:
        document.metadata['embedded_image_extraction'] = 'disabled'
        return
    pdf = pdfium.PdfDocument(content)
    try:
        # Inspect actual image objects on every page. Docling text presence is
        # irrelevant: a PDF may contain both prose and image-only appendices.
        extracted = _extract_embedded_images(pdf, ['text'] * len(pdf), raw,
            'docling_embedded', _normalize_image_quality(CONFIG.pdf_jpeg_quality))
    finally:
        pdf.close()
    source_types = {}
    for page_index, images in extracted.items():
        for ref, encoded, _top, bbox in images:
            marker = f"![{Path(ref).name}]({ref})"
            separator = '\n\n' if document.content else ''
            start = len(document.content) + len(separator)
            document.content += separator + marker
            locator = {'type': 'pdf', 'page': page_index + 1, 'mapping': 'exact'}
            if bbox:
                locator['bbox'] = bbox
            document.source_blocks.append({'start': start, 'end': len(document.content),
                'locator': locator, 'attributes': {'source': 'pdf_embedded_image'}})
            document.images[ref] = encoded
            source_types[ref] = 'pdf_text_layer'
    document.metadata.update({'embedded_image_count': len(source_types),
        'image_source_type': 'pdf_text_layer', 'image_source_types': json.dumps(source_types)})
