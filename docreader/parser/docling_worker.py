"""Isolated Docling environment entry point. No user-controlled commands or URLs."""
import json
import sys
from pathlib import Path
from importlib.metadata import version
from docling_export import export_document
from pdf_display_geometry import attach_display_geometry
from docling.document_converter import DocumentConverter, PdfFormatOption
from docling.datamodel.base_models import InputFormat
from docling.datamodel.pipeline_options import PdfPipelineOptions
from docling.datamodel.accelerator_options import AcceleratorOptions, AcceleratorDevice

if __name__ == '__main__':
    opts = PdfPipelineOptions(do_ocr=False, do_table_structure=True)
    opts.accelerator_options = AcceleratorOptions(num_threads=2, device=AcceleratorDevice.CPU)
    opts.document_timeout = 180
    source = Path(sys.argv[1])
    is_pdf = source.suffix.lower() == '.pdf'
    result = DocumentConverter(format_options={InputFormat.PDF: PdfFormatOption(pipeline_options=opts)}).convert(source)
    if str(result.status).split('.')[-1] != 'SUCCESS':
        raise RuntimeError('Docling conversion incomplete')
    doc = result.document
    if is_pdf:
        data = export_document(doc)
        try:
            attach_display_geometry(data, source)
        except Exception as error:
            data['display_geometry_warning'] = type(error).__name__
    else:
        # Native Office/HTML backends have no verified PDF coordinates. Keep
        # their structured Markdown and let citation preview use exact quotes.
        data = {'content': doc.export_to_markdown(), 'source_blocks': [], 'pages': len(doc.pages)}
    data['version'] = version('docling')
    Path(sys.argv[2]).write_text(json.dumps(data, ensure_ascii=False))
