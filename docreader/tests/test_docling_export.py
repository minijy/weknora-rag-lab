import unittest
from types import SimpleNamespace as N
from docreader.parser.docling_export import export_document


class ExportTests(unittest.TestCase):
    def item(self, key, text, page=1, label='text', layer='body'):
        box = N(l=10, t=80, r=70, b=90)
        box.to_top_left_origin = lambda height: box
        return N(self_ref=key, text=text, label=label, content_layer=layer,
                 prov=[N(page_no=page, bbox=box)])

    def test_furniture_is_preserved_with_coordinates_without_duplicating_body(self):
        body = self.item('a', '正文金额 £10.25')
        note = self.item('b', '(a) 附注')
        footer = self.item('c', '£9.99', label='page_footer', layer='furniture')
        repeated = self.item('d', '£9.99', page=2, label='page_footer', layer='furniture')
        header = self.item('e', '页眉', label='page_header', layer='furniture')
        hidden = self.item('f', '不可见内容', layer='invisible')
        doc = N(body='body-root', furniture='footer-root', pages={i:N(size=N(width=100,height=100)) for i in [1,2]})
        doc.iterate_items = lambda root, included_content_layers: ((x,0) for x in
            ([body,note,footer] if root=='body-root' else [header,footer,repeated,hidden]))
        result = export_document(doc)
        self.assertEqual(result['content'], '页眉\n\n正文金额 £10.25\n\n(a) 附注\n\n£9.99\n\n£9.99')
        self.assertEqual(len(result['source_blocks']),5)
        for block in result['source_blocks']:
            self.assertTrue(result['content'][block['start']:block['end']])
            self.assertEqual(block['locator']['bbox'],[.1,.8,.7,.9])
        self.assertEqual(result['source_blocks'][3]['attributes']['content_layer'],'furniture')

    def test_body_reading_order_is_not_reordered_by_vertical_coordinates(self):
        left = self.item('left','左栏末段')
        right = self.item('right','右栏首段')
        right.prov[0].bbox.t=10
        doc=N(body='body',furniture=None,pages={1:N(size=N(width=100,height=100))})
        doc.iterate_items=lambda **kwargs:iter([(left,0),(right,0)])
        self.assertEqual(export_document(doc)['content'],'左栏末段\n\n右栏首段')


class DisplayGeometryTests(unittest.TestCase):
    def test_display_runs_only_use_recognized_text_and_allow_different_reading_order(self):
        from docreader.parser.pdf_display_geometry import align_words
        words=[{'text':'日期','bbox':[.1,.2,.2,.3]},{'text':'Name','bbox':[.7,.1,.8,.2]}]
        text='Name 日期'
        runs=align_words(text,words)
        self.assertEqual([text[r['start']:r['end']] for r in runs],['Name','日期'])
        self.assertEqual(runs[1]['bbox'],[.1,.2,.2,.3])
        self.assertEqual(align_words('Name',words),[])
        self.assertEqual(align_words('Name 缺失',words),[])


class PageNumberTests(unittest.TestCase):
    def test_only_confirmed_bottom_page_ordinal_is_outside_indexed_text(self):
        factory=ExportTests()
        number=factory.item('page-number','2',page=2,label='page_footer',layer='furniture')
        number.prov[0].bbox.t=95;number.prov[0].bbox.b=97
        price=factory.item('price','£7.50',page=2,label='page_footer',layer='furniture')
        body=factory.item('body','2',page=1,label='text')
        doc=N(body='b',furniture='f',pages={i:N(size=N(width=100,height=100)) for i in [1,2]})
        doc.iterate_items=lambda root,**kwargs:iter((x,0) for x in ([body] if root=='b' else [number,price]))
        data=export_document(doc)
        self.assertEqual(data['content'],'2\n\n£7.50')
        self.assertEqual(data['review_only_blocks'][0]['text'],'2')
        self.assertEqual(data['review_only_blocks'][0]['locator']['page'],2)

class FigureRegionTests(unittest.TestCase):
    def test_picture_without_text_still_exports_ocr_region(self):
        picture = ExportTests().item('figure', '', label='picture')
        doc=N(body='body',furniture=None,pages={1:N(size=N(width=100,height=100))})
        doc.iterate_items=lambda **kwargs:iter([(picture,0)])
        data=export_document(doc)
        self.assertEqual(data['content'], '')
        self.assertEqual(data['picture_regions'], [{'page':1,'bbox':[.1,.8,.7,.9]}])
