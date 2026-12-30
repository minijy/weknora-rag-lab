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
            'layout_warning': ('Experimental: footnotes and article order require comparison with the original PDF.' if file_type == 'pdf' else 'Experimental text/table extraction. Referenced DOCX and inline HTML images use configured OCR; native page coordinates may be unavailable.'),
        })

        if file_type in ('docx', 'html', 'htm'):
            attach_office_html_images(document, content, file_type)

        if file_type == 'pdf':
            attach_pdf_embedded_images(document, content, file_name)
            attach_pdf_figure_regions(document, content, data.get('picture_regions', []))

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


def attach_pdf_figure_regions(document: Document, content: bytes, regions: list) -> None:
    """Render detected figures, including vector charts, for the configured OCR.

    This is a figure crop, never a synthetic text image or a whole-document scan.
    Only previously rendered figure crops are deduplicated. An overlapping native raster may omit vector labels printed over it.
    """
    import base64
    import io
    import pypdfium2 as pdfium
    pdf = pdfium.PdfDocument(content)
    types = json.loads(document.metadata.get('image_source_types', '{}'))
    try:
        for index, region in enumerate(regions):
            page_no, box = region.get('page'), region.get('bbox')
            if not isinstance(page_no, int) or not 1 <= page_no <= len(pdf) or not isinstance(box, list) or len(box) != 4:
                continue
            l, t, r, b = box
            if not (0 <= l < r <= 1 and 0 <= t < b <= 1):
                continue
            area = (r-l)*(b-t)
            duplicate = False
            for source in document.source_blocks:
                loc = source.get('locator', {})
                other = loc.get('bbox')
                if source.get('attributes', {}).get('source') != 'docling_figure_crop' or loc.get('page') != page_no or not other:
                    continue
                inter = max(0, min(r,other[2])-max(l,other[0])) * max(0,min(b,other[3])-max(t,other[1]))
                union = area + (other[2]-other[0])*(other[3]-other[1])-inter
                if union > 0 and inter/union > .8:
                    duplicate = True
                    break
            if duplicate:
                continue
            page = pdf[page_no-1]
            bitmap = page.render(scale=2)
            image = bitmap.to_pil().convert('RGB')
            crop = image.crop((round(l*image.width), round(t*image.height), round(r*image.width), round(b*image.height)))
            buf = io.BytesIO()
            crop.save(buf, format='PNG')
            ref = f'images/docling_figure_{page_no}_{index}.png'
            marker = f'![figure]({ref})'
            start = len(document.content) + (2 if document.content else 0)
            document.content += ('\n\n' if document.content else '') + marker
            document.images[ref] = base64.b64encode(buf.getvalue()).decode('ascii')
            document.source_blocks.append({'start': start, 'end': len(document.content),
                'locator': {'type': 'pdf', 'page': page_no, 'bbox': box, 'mapping': 'exact'},
                'attributes': {'source': 'docling_figure_crop'}})
            types[ref] = 'pdf_text_layer'
            bitmap.close()
            page.close()
    finally:
        pdf.close()
    document.metadata['image_source_types'] = json.dumps(types)
    document.metadata['embedded_image_count'] = len(document.images)


def attach_office_html_images(document: Document, content: bytes, file_type: str) -> None:
    """Extract actual referenced embedded images, without inventing page boxes.

    HTML accepts inline data images only: parsing must not fetch remote URLs.
    DOCX uses the existing native parser to resolve referenced image relations.
    """
    import base64
    import io
    from PIL import Image
    images = []
    if file_type == 'docx':
        import zipfile
        import posixpath
        from lxml import etree
        with zipfile.ZipFile(io.BytesIO(content)) as z:
            ns = {'a': 'http://schemas.openxmlformats.org/drawingml/2006/main',
                  'r': 'http://schemas.openxmlformats.org/officeDocument/2006/relationships'}
            root = etree.fromstring(z.read('word/document.xml'))
            rels = etree.fromstring(z.read('word/_rels/document.xml.rels'))
            targets = {r.get('Id'): r.get('Target') for r in rels if r.get('TargetMode') != 'External'}
            for blip in root.findall('.//a:blip', ns):
                target = targets.get(blip.get('{'+ns['r']+'}embed'))
                if not target:
                    continue
                name = posixpath.normpath(posixpath.join('word', target))
                if not name.startswith('word/media/'):
                    continue
                entry = z.getinfo(name)
                if entry.file_size <= 32 << 20:
                    images.append(z.read(name))
    else:
        from bs4 import BeautifulSoup
        soup = BeautifulSoup(content, 'html.parser')
        for img in soup.find_all('img'):
            src = img.get('src', '')
            if src.startswith('data:image/') and ';base64,' in src and len(src) < 44 << 20:
                try:
                    images.append(base64.b64decode(src.split(';base64,',1)[1], validate=True))
                except ValueError:
                    continue
    for index, raw in enumerate(images):
        with Image.open(io.BytesIO(raw)) as image:
            if image.width * image.height > 24_000_000:
                raise ValueError('embedded image exceeds pixel limit')
            image.load()
            buf = io.BytesIO()
            image.convert('RGB').save(buf, format='PNG')
        ref = f'images/{file_type}_embedded_{index}.png'
        marker = f'![embedded image {index+1}]({ref})'
        start = len(document.content) + (2 if document.content else 0)
        document.content += ('\n\n' if document.content else '') + marker
        document.images[ref] = base64.b64encode(buf.getvalue()).decode('ascii')
        document.source_blocks.append({'start':start,'end':len(document.content),
            'locator': {'type': 'docx' if file_type == 'docx' else 'html', 'source_id': ref, 'mapping': 'exact'},
            'attributes': {'source':file_type+'_embedded_image','source_image_index':index+1,
                           'coordinate_space':'image','page_mapping':'unavailable'}})
    document.metadata['embedded_image_count'] = len(document.images)
