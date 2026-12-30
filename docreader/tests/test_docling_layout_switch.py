import unittest
from unittest.mock import patch
from docreader.parser.pdf_parser import PDFParser
from docreader.models.document import Document

class DoclingSwitchTests(unittest.TestCase):
    @patch('docreader.parser.pdf_parser._pdf_access_issue', return_value=None)
    def test_stream_honors_opt_in(self, _):
        doc=Document(content='record',source_blocks=[])
        with patch('docreader.parser.docling_layout.parse_docling_layout',return_value=doc) as call:
            result=PDFParser(file_name='x.pdf',pdf_docling_layout='true').parse_stream(b'%PDF-test')
            self.assertEqual(result.document.content,'record');call.assert_called_once()
    def test_default_off(self):
        self.assertFalse(PDFParser()._docling_layout)
    @patch('docreader.parser.pdf_parser._pdf_access_issue', return_value=None)
    def test_force_scanned_conflict(self,_):
        with self.assertRaises(ValueError):PDFParser(pdf_docling_layout='true',pdf_force_scanned='true').parse_stream(b'%PDF-test')
    def test_unconfigured_fails_explicitly(self):
        from docreader.parser.docling_layout import parse_docling_layout
        with patch.dict('os.environ',{'DOCREADER_DOCLING_PYTHON':''}):
            with self.assertRaises(ValueError):parse_docling_layout(b'%PDF-test','test.pdf')

class DoclingFurnitureManifestTests(unittest.TestCase):
    def test_adapter_preserves_footer_category_and_position(self):
        import json
        import sys
        from pathlib import Path
        from types import SimpleNamespace
        from docreader.parser.docling_layout import parse_docling_layout
        from docreader.parser.parse_manifest import finalize_parse_manifest
        content='正文 £20.00\n\n£9.99'
        start=content.index('£9.99')
        data={'content':content,'pages':1,'version':'test','source_blocks':[
            {'start':0,'end':start-2,'locator':{'type':'pdf','page':1,'bbox':[.1,.1,.9,.4]},'attributes':{'docling_label':'text','content_layer':'body'}},
            {'start':start,'end':len(content),'locator':{'type':'pdf','page':1,'bbox':[.1,.9,.3,.95]},'attributes':{'docling_label':'page_footer','content_layer':'furniture'}}]}
        def run(args,**kwargs):
            Path(args[-1]).write_text(json.dumps(data))
            return SimpleNamespace(returncode=0)
        with patch.dict('os.environ',{'DOCREADER_DOCLING_PYTHON':sys.executable}), patch('docreader.parser.docling_layout.subprocess.run',side_effect=run), patch('docreader.parser.docling_layout.attach_pdf_embedded_images'), patch('docreader.parser.docling_layout.attach_pdf_figure_regions'):
            doc=parse_docling_layout(b'%PDF-test','test.pdf')
        finalize_parse_manifest(doc,file_type='pdf')
        footer=next(b for b in doc.parse_manifest.blocks if b.kind=='page_footer')
        self.assertEqual(doc.content[footer.start:footer.end],'£9.99')
        self.assertEqual(footer.locator['bbox'],[.1,.9,.3,.95])
        self.assertEqual(footer.attributes['content_layer'],'furniture')
        self.assertEqual(doc.parse_manifest.report.status,'completed')

class DoclingDocumentRoutingTests(unittest.TestCase):
    def test_supported_types_route_unary_and_stream_when_enabled(self):
        from docreader.parser.parser import Parser
        for kind in ['pdf','docx','pptx','xlsx','html','htm','md','markdown','csv']:
            for method in ['parse_file','parse_file_stream']:
                with self.subTest(kind=kind, method=method), patch('docreader.parser.parser._validated_file_type',return_value=kind), patch('docreader.parser.docling_layout.parse_docling_layout',return_value=Document(content='result')) as convert:
                    result=getattr(Parser(),method)('sample.'+kind,kind,b'data',engine_overrides={'docling_layout':'true'})
                    self.assertEqual((result.document if method.endswith('stream') else result).content,'result')
                    convert.assert_called_once_with(b'data','sample.'+kind,kind)
    def test_package_validation_still_precedes_docling(self):
        from docreader.parser.parser import Parser
        with patch('docreader.parser.docling_layout.parse_docling_layout') as convert:
            with self.assertRaises(ValueError):
                Parser().parse_file('bad.docx','docx',b'not an office package',engine_overrides={'docling_layout':'true'})
            convert.assert_not_called()
    def test_unsupported_type_follows_original_parser(self):
        from docreader.parser.parser import Parser
        with patch('docreader.parser.docling_layout.parse_docling_layout') as convert:
            with self.assertRaises(ValueError):
                Parser().parse_file('bad.unknown','unknown',b'text',engine_overrides={'docling_layout':'true'})
            convert.assert_not_called()

class DoclingPDFEmbeddedImageTests(unittest.TestCase):
    def test_stream_reports_embedded_payload_count(self):
        from docreader.parser.parser import Parser
        doc = Document(content='![original](images/a.jpg)', images={'images/a.jpg':'aW1hZ2U='})
        with patch('docreader.parser.parser._validated_file_type',return_value='pdf'), patch('docreader.parser.docling_layout.parse_docling_layout',return_value=doc):
            stream=Parser().parse_file_stream('x.pdf','pdf',b'data',engine_overrides={'docling_layout':'true'})
        self.assertEqual(stream.image_count,1)
        self.assertEqual(stream.document.images,doc.images)

    def test_native_images_receive_markers_positions_and_pending_review(self):
        from docreader.tests.test_source_locator_pdf import pdf_fixture
        from docreader.parser.docling_layout import attach_pdf_embedded_images
        from docreader.parser.parse_manifest import finalize_parse_manifest
        doc=Document(content='Layout body',source_blocks=[])
        extracted={0:[('images/actual.jpg','aW1hZ2U=',500,[.1,.2,.8,.7])]}
        # Native object extraction is separately covered by real original replay.
        with patch('docreader.parser.pdf_parser._extract_embedded_images',return_value=extracted):
            attach_pdf_embedded_images(doc,pdf_fixture([{'lines':[('Original body',50,700)]}]),'x.pdf')
        finalize_parse_manifest(doc,file_type='pdf')
        self.assertTrue(doc.content.startswith('Layout body'))
        self.assertEqual(doc.images,{'images/actual.jpg':'aW1hZ2U='})
        image=next(b for b in doc.parse_manifest.blocks if b.kind=='image')
        self.assertEqual(image.locator['page'],1)
        self.assertEqual(image.locator['bbox'],[.1,.2,.8,.7])
        self.assertEqual(image.status,'pending')
        self.assertEqual(doc.metadata['embedded_image_count'],1)
