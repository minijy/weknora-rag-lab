from unittest.mock import patch
from docreader.parser import pdf_parser as p

class Page:
    def get_textpage(self):
        return object()

def probe(text, order):
    chars=[dict(ch=ch,x0=n*6,x1=n*6+5,y0=10,y1=20,i=order[n]) for n,ch in enumerate(text)]
    with patch.object(p,'_page_chars',return_value=(chars,600)), patch.object(p,'_close_pdfium_resource'):
        return p._has_displaced_inline_runs(Page(),None)

def test_detects_displaced_emphasis_without_keyword_matching():
    text='Readers cannot change the encrypted value'
    order=list(range(len(text)))
    for n in range(8,14): order[n]+=200
    assert probe(text,order)

def test_keeps_ordered_text():
    text='Readers cannot change the encrypted value'
    assert not probe(text,list(range(len(text))))

def test_ignores_rtl_line():
    text='العربية العربية العربية'
    assert not probe(text,list(reversed(range(len(text)))))


def test_geometry_cannot_split_or_drop_source_words():
    assert p._preserves_source_words("A reader cannot update the value", "A reader cannot update the value")
    assert p._preserves_source_words("the value cannot update reader", "reader cannot update the value")
    assert not p._preserves_source_words("MUST NOT modify content", "M UST NOT modify content")
    assert not p._preserves_source_words("never modify payload", "modify payload")


def test_preserves_short_words_and_short_negation():
    assert not p._preserves_source_words("no changes", "changes")
    assert not p._preserves_source_words("a field is fixed", "field is fixed")
    assert p._preserves_source_words("no changes", "no changes")


def test_geometry_cannot_drop_or_invent_decimal_glyphs():
    assert not p._preserves_source_words("amount 150", "amount 15")
    assert not p._preserves_source_words("amount 15", "amount 150")
    assert p._preserves_source_words("2Section 24.5", "2Section 24.5")
    assert not p._preserves_source_words("مبلغ ١٥٠", "مبلغ ١٥")
